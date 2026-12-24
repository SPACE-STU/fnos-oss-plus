package ftp

import (
	"bufio"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"fnososs/internal/store"
)

// Server is a minimal FTP gateway over the S3 store. Buckets are exposed as
// top-level directories. Authentication uses S3 AccessKey/SecretKey and
// honours key bucket scope and read-only flags.
type Server struct {
	Store  *store.Store
	Logger *slog.Logger
	// PassiveAddr is the IPv4 address advertised in PASV replies (needed
	// behind Docker/NAT). Empty uses the control connection local address.
	PassiveAddr string
	// PassivePorts is an optional inclusive range "min-max" for passive data
	// listeners so container port mappings can forward them.
	PassivePorts string
}

func (s *Server) listenPassive() (net.Listener, int, error) {
	if s.PassivePorts != "" {
		parts := strings.SplitN(s.PassivePorts, "-", 2)
		if len(parts) == 2 {
			lo, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			hi, e2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if e1 == nil && e2 == nil && hi >= lo {
				for p := lo; p <= hi; p++ {
					if ln, err := net.Listen("tcp", fmt.Sprintf(":%d", p)); err == nil {
						return ln, p, nil
					}
				}
				return nil, 0, errors.New("no free passive port")
			}
		}
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

func (s *Server) advertisedIP(sess *session) string {
	if s.PassiveAddr != "" {
		return s.PassiveAddr
	}
	if ta, ok := sess.conn.LocalAddr().(*net.TCPAddr); ok && ta.IP.To4() != nil {
		return ta.IP.String()
	}
	return "127.0.0.1"
}

// Serve accepts FTP control connections until the listener is closed.
func (s *Server) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

type session struct {
	srv    *Server
	conn   net.Conn
	rw     *bufio.ReadWriter
	key    store.APIKey
	authed bool
	cwd    string
	pasv   net.Listener
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	sess := &session{srv: s, conn: conn, rw: bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)), cwd: "/"}
	sess.reply(220, "fnos-oss FTP ready")
	for {
		line, err := sess.rw.ReadString('\n')
		if err != nil {
			sess.closePasv()
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		cmd, arg := line, ""
		if i := strings.IndexByte(line, ' '); i >= 0 {
			cmd, arg = strings.ToUpper(line[:i]), strings.TrimSpace(line[i+1:])
		} else {
			cmd = strings.ToUpper(cmd)
		}
		if cmd == "QUIT" {
			sess.reply(221, "bye")
			sess.closePasv()
			return
		}
		sess.dispatch(cmd, arg)
	}
}

func (sess *session) reply(code int, msg string) {
	fmt.Fprintf(sess.rw, "%d %s\r\n", code, msg)
	sess.rw.Flush()
}

func (sess *session) closePasv() {
	if sess.pasv != nil {
		sess.pasv.Close()
		sess.pasv = nil
	}
}

func normalizeFTPPath(base, arg string) string {
	p := arg
	if p == "" {
		p = base
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return path.Clean(path.Join(base, p))
}

// splitVPath maps a virtual path to bucket and object key.
func splitVPath(p string) (bucket, key string) {
	trim := strings.TrimPrefix(path.Clean("/"+p), "/")
	if trim == "" || trim == "." {
		return "", ""
	}
	parts := strings.SplitN(trim, "/", 2)
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[0], parts[1]
}

func (sess *session) allowed(bucket string) bool {
	if bucket == "" {
		return true
	}
	return sess.key.AllowsBucket(bucket)
}

func (sess *session) openData() (net.Conn, error) {
	ln := sess.pasv
	sess.pasv = nil
	if ln == nil {
		return nil, errors.New("no passive listener")
	}
	defer ln.Close()
	if tl, ok := ln.(*net.TCPListener); ok {
		tl.SetDeadline(time.Now().Add(30 * time.Second))
	}
	return ln.Accept()
}

func (sess *session) dispatch(cmd, arg string) {
	needAuth := func() bool {
		if !sess.authed {
			sess.reply(530, "Please login with USER and PASS.")
			return false
		}
		return true
	}
	needWrite := func() bool {
		if sess.key.ReadOnly {
			sess.reply(550, "Permission denied (read-only key).")
			return false
		}
		return true
	}
	switch cmd {
	case "USER":
		sess.key = store.APIKey{}
		sess.authed = false
		if arg == "" {
			sess.reply(530, "Invalid username.")
			return
		}
		sess.key.AccessKey = arg
		sess.reply(331, "User name okay, need password.")
	case "PASS":
		key, err := sess.srv.Store.GetKey(sess.key.AccessKey)
		if err != nil || !key.Enabled || subtle.ConstantTimeCompare([]byte(key.SecretKey), []byte(arg)) != 1 {
			sess.reply(530, "Login incorrect.")
			return
		}
		sess.key = key
		sess.authed = true
		sess.reply(230, "User logged in.")
	case "SYST":
		sess.reply(215, "UNIX Type: L8")
	case "FEAT":
		sess.reply(211, "Features:")
		for _, f := range []string{"UTF8", "SIZE", "MDTM", "PASV", "EPSV"} {
			fmt.Fprintf(sess.rw, " %s\r\n", f)
		}
		sess.reply(211, "End")
	case "OPTS":
		sess.reply(200, "OK")
	case "NOOP":
		sess.reply(200, "OK")
	case "TYPE":
		sess.reply(200, "Type set to "+arg)
	case "PWD", "XPWD":
		if !needAuth() {
			return
		}
		sess.reply(257, "\""+sess.cwd+"\" is current directory.")
	case "CWD", "XCWD":
		if !needAuth() {
			return
		}
		target := normalizeFTPPath(sess.cwd, arg)
		if target == "/" {
			sess.cwd = "/"
			sess.reply(250, "Directory changed.")
			return
		}
		bucket, key := splitVPath(target)
		if !sess.allowed(bucket) {
			sess.reply(550, "Permission denied.")
			return
		}
		if _, err := sess.srv.Store.GetBucket(bucket); err != nil {
			sess.reply(550, "No such directory.")
			return
		}
		if key != "" {
			res, err := sess.srv.Store.ListObjects(bucket, key+"/", "", "", 1)
			if err != nil || len(res.Objects) == 0 && len(res.CommonPrefixes) == 0 {
				sess.reply(550, "No such directory.")
				return
			}
		}
		sess.cwd = target
		sess.reply(250, "Directory changed.")
	case "CDUP", "XCUP":
		if !needAuth() {
			return
		}
		sess.cwd = normalizeFTPPath(sess.cwd, "..")
		sess.reply(250, "Directory changed.")
	case "PASV":
		if !needAuth() {
			return
		}
		sess.closePasv()
		ln, port, err := sess.srv.listenPassive()
		if err != nil {
			sess.reply(425, "Cannot open passive listener.")
			return
		}
		sess.pasv = ln
		ip := net.ParseIP(sess.srv.advertisedIP(sess)).To4()
		if ip == nil {
			ip = net.IPv4(127, 0, 0, 1)
		}
		sess.reply(227, fmt.Sprintf("Entering Passive Mode (%d,%d,%d,%d,%d,%d).", ip[0], ip[1], ip[2], ip[3], port/256, port%256))
	case "EPSV":
		if !needAuth() {
			return
		}
		sess.closePasv()
		ln, port, err := sess.srv.listenPassive()
		if err != nil {
			sess.reply(425, "Cannot open passive listener.")
			return
		}
		sess.pasv = ln
		sess.reply(229, fmt.Sprintf("Entering Extended Passive Mode (|||%d|).", port))
	case "SIZE":
		if !needAuth() {
			return
		}
		bucket, key := splitVPath(normalizeFTPPath(sess.cwd, arg))
		if key == "" || !sess.allowed(bucket) {
			sess.reply(550, "No such file.")
			return
		}
		o, err := sess.srv.Store.GetObject(bucket, key)
		if err != nil || o.DeleteMarker {
			sess.reply(550, "No such file.")
			return
		}
		sess.reply(213, fmt.Sprintf("%d", o.Size))
	case "MDTM":
		if !needAuth() {
			return
		}
		bucket, key := splitVPath(normalizeFTPPath(sess.cwd, arg))
		if key == "" || !sess.allowed(bucket) {
			sess.reply(550, "No such file.")
			return
		}
		o, err := sess.srv.Store.GetObject(bucket, key)
		if err != nil || o.DeleteMarker {
			sess.reply(550, "No such file.")
			return
		}
		sess.reply(213, o.ModTime.UTC().Format("20060102150405"))
	case "MKD", "XMKD":
		if !needAuth() || !needWrite() {
			return
		}
		target := normalizeFTPPath(sess.cwd, arg)
		bucket, key := splitVPath(target)
		if bucket == "" || key != "" {
			sess.reply(550, "FTP gateway only supports bucket-level directories.")
			return
		}
		if _, err := sess.srv.Store.CreateBucket(bucket); err != nil {
			sess.reply(550, "Cannot create directory: "+err.Error())
			return
		}
		sess.reply(257, "\""+target+"\" created.")
	case "RMD", "XRMD":
		if !needAuth() || !needWrite() {
			return
		}
		target := normalizeFTPPath(sess.cwd, arg)
		bucket, key := splitVPath(target)
		if bucket == "" || key != "" {
			sess.reply(550, "FTP gateway only removes bucket-level directories.")
			return
		}
		if err := sess.srv.Store.DeleteBucket(bucket); err != nil {
			sess.reply(550, "Cannot remove directory: "+err.Error())
			return
		}
		sess.reply(250, "Directory removed.")
	case "DELE":
		if !needAuth() || !needWrite() {
			return
		}
		bucket, key := splitVPath(normalizeFTPPath(sess.cwd, arg))
		if bucket == "" || key == "" || !sess.allowed(bucket) {
			sess.reply(550, "Permission denied.")
			return
		}
		if _, err := sess.srv.Store.DeleteObject(bucket, key); err != nil {
			sess.reply(550, "Delete failed: "+err.Error())
			return
		}
		sess.reply(250, "File deleted.")
	case "LIST", "NLST":
		if !needAuth() {
			return
		}
		target := normalizeFTPPath(sess.cwd, arg)
		bucket, key := splitVPath(target)
		if !sess.allowed(bucket) {
			sess.reply(550, "Permission denied.")
			return
		}
		data, err := sess.openData()
		if err != nil {
			sess.reply(425, "Use PASV first.")
			return
		}
		defer data.Close()
		sess.reply(150, "Opening data connection.")
		err = sess.writeListing(data, bucket, key, cmd == "NLST")
		if err != nil {
			sess.reply(426, "Listing failed: "+err.Error())
			return
		}
		sess.reply(226, "Transfer complete.")
	case "RETR":
		if !needAuth() {
			return
		}
		bucket, key := splitVPath(normalizeFTPPath(sess.cwd, arg))
		if bucket == "" || key == "" || !sess.allowed(bucket) {
			sess.reply(550, "Permission denied.")
			return
		}
		f, _, err := sess.srv.Store.OpenObject(bucket, key)
		if err != nil {
			sess.reply(550, "No such file.")
			return
		}
		defer f.Close()
		data, err := sess.openData()
		if err != nil {
			sess.reply(425, "Use PASV first.")
			return
		}
		defer data.Close()
		sess.reply(150, "Opening data connection.")
		if _, err := io.Copy(data, f); err != nil {
			sess.reply(426, "Transfer failed: "+err.Error())
			return
		}
		sess.reply(226, "Transfer complete.")
	case "STOR":
		if !needAuth() || !needWrite() {
			return
		}
		bucket, key := splitVPath(normalizeFTPPath(sess.cwd, arg))
		if bucket == "" || key == "" || !sess.allowed(bucket) {
			sess.reply(550, "Permission denied.")
			return
		}
		if _, err := sess.srv.Store.GetBucket(bucket); err != nil {
			sess.reply(550, "No such bucket.")
			return
		}
		data, err := sess.openData()
		if err != nil {
			sess.reply(425, "Use PASV first.")
			return
		}
		defer data.Close()
		sess.reply(150, "Opening data connection.")
		tmp, err := sess.srv.Store.TempFile()
		if err != nil {
			sess.reply(451, "Local error: "+err.Error())
			return
		}
		tmpName := tmp.Name()
		h := md5.New()
		n, err := io.Copy(io.MultiWriter(tmp, h), data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			meta := store.Object{Key: key, Size: n, ETag: hex.EncodeToString(h.Sum(nil)), ModTime: time.Now().UTC(), ContentType: ftpContentType(key)}
			if old, gerr := sess.srv.Store.GetObject(bucket, key); gerr == nil {
				meta.ContentType = old.ContentType
			}
			err = sess.srv.Store.SaveObjectFile(bucket, meta, tmpName)
		}
		os.Remove(tmpName)
		if err != nil {
			sess.reply(451, "Upload failed: "+err.Error())
			return
		}
		sess.reply(226, "Transfer complete.")
	default:
		sess.reply(502, "Command not implemented.")
	}
}

func ftpContentType(key string) string {
	switch strings.ToLower(path.Ext(key)) {
	case ".txt", ".log", ".md", ".csv":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	}
	return "application/octet-stream"
}

func (sess *session) writeListing(w io.Writer, bucket, key string, namesOnly bool) error {
	if bucket == "" {
		buckets, err := sess.srv.Store.ListBuckets()
		if err != nil {
			return err
		}
		for _, b := range buckets {
			if !sess.allowed(b.Name) {
				continue
			}
			if namesOnly {
				fmt.Fprintf(w, "%s\r\n", b.Name)
			} else {
				fmt.Fprintf(w, "drwxr-xr-x 1 fnos fnos 0 %s %s\r\n", b.Created.UTC().Format("Jan 02 15:04"), b.Name)
			}
		}
		return nil
	}
	if _, err := sess.srv.Store.GetBucket(bucket); err != nil {
		return err
	}
	prefix := ""
	if key != "" {
		prefix = strings.TrimSuffix(key, "/") + "/"
	}
	res, err := sess.srv.Store.ListObjects(bucket, prefix, "", "", 1000)
	if err != nil {
		return err
	}
	seenDirs := map[string]bool{}
	for _, o := range res.Objects {
		rest := strings.TrimPrefix(o.Key, prefix)
		if rest == "" {
			continue
		}
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			dir := rest[:i]
			if !seenDirs[dir] {
				seenDirs[dir] = true
				if namesOnly {
					fmt.Fprintf(w, "%s\r\n", dir)
				} else {
					fmt.Fprintf(w, "drwxr-xr-x 1 fnos fnos 0 %s %s\r\n", o.ModTime.UTC().Format("Jan 02 15:04"), dir)
				}
			}
			continue
		}
		if namesOnly {
			fmt.Fprintf(w, "%s\r\n", rest)
		} else {
			fmt.Fprintf(w, "-rw-r--r-- 1 fnos fnos %d %s %s\r\n", o.Size, o.ModTime.UTC().Format("Jan 02 15:04"), rest)
		}
	}
	return nil
}
