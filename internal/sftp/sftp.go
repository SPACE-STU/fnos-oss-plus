package sftp

import (
	"bytes"
	"crypto/ed25519"
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"strings"
	"time"

	"fnososs/internal/store"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Server exposes the store over SFTP with password auth using S3 API keys.
type Server struct {
	Store  *store.Store
	Logger *slog.Logger
}

// Serve accepts SSH connections until the listener is closed.
func (s *Server) Serve(ln net.Listener) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return err
	}
	sc := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			key, err := s.Store.GetKey(c.User())
			if err != nil || !key.Enabled || subtle.ConstantTimeCompare([]byte(key.SecretKey), pass) != 1 {
				return nil, errors.New("invalid credentials")
			}
			return &ssh.Permissions{Extensions: map[string]string{"accessKey": key.AccessKey}}, nil
		},
	}
	sc.AddHostKey(signer)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handleConn(conn, sc)
	}
}

func (s *Server) handleConn(nc net.Conn, sc *ssh.ServerConfig) {
	sconn, chans, reqs, err := ssh.NewServerConn(nc, sc)
	if err != nil {
		nc.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	access := ""
	if sconn.Permissions != nil {
		access = sconn.Permissions.Extensions["accessKey"]
	}
	key, _ := s.Store.GetKey(access)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			newCh.Reject(ssh.UnknownChannelType, "unsupported channel type")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range chReqs {
				ok := req.WantReply
				if req.Type == "subsystem" && len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
					if ok {
						req.Reply(true, nil)
					}
					return
				}
				if ok {
					req.Reply(false, nil)
				}
			}
		}()
		go func() {
			defer ch.Close()
			hs := &handlers{st: s.Store, key: key}
			srv := sftp.NewRequestServer(ch, sftp.Handlers{FileGet: hs, FilePut: hs, FileCmd: hs, FileList: hs})
			srv.Serve()
		}()
	}
}

type handlers struct {
	st  *store.Store
	key store.APIKey
}

type info struct {
	name    string
	size    int64
	modTime time.Time
	isDir   bool
}

func (i info) Name() string { return i.name }
func (i info) Size() int64  { return i.size }
func (i info) Mode() os.FileMode {
	if i.isDir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (i info) ModTime() time.Time { return i.modTime }
func (i info) IsDir() bool        { return i.isDir }
func (i info) Sys() any           { return nil }

type listerAt []os.FileInfo

func (l listerAt) ListAt(f []os.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(f, l[off:])
	return n, nil
}

func (h *handlers) resolve(p string) (string, string) {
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

func (h *handlers) allowed(bucket string) bool {
	return bucket == "" || h.key.AllowsBucket(bucket)
}

func (h *handlers) Fileread(req *sftp.Request) (io.ReaderAt, error) {
	bucket, key := h.resolve(req.Filepath)
	if bucket == "" || key == "" || !h.allowed(bucket) {
		return nil, os.ErrPermission
	}
	f, _, err := h.st.OpenObject(bucket, key)
	if err != nil {
		return nil, os.ErrNotExist
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(data), nil
}

func (h *handlers) Filewrite(req *sftp.Request) (io.WriterAt, error) {
	if h.key.ReadOnly {
		return nil, os.ErrPermission
	}
	bucket, key := h.resolve(req.Filepath)
	if bucket == "" || key == "" || !h.allowed(bucket) {
		return nil, os.ErrPermission
	}
	if _, err := h.st.GetBucket(bucket); err != nil {
		return nil, os.ErrNotExist
	}
	tmp, err := h.st.TempFile()
	if err != nil {
		return nil, err
	}
	return &putFile{st: h.st, bucket: bucket, key: key, tmp: tmp}, nil
}

type putFile struct {
	st     *store.Store
	bucket string
	key    string
	tmp    *os.File
}

func (p *putFile) WriteAt(b []byte, off int64) (int, error) { return p.tmp.WriteAt(b, off) }

func (p *putFile) Close() error {
	name := p.tmp.Name()
	if err := p.tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	defer os.Remove(name)
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	st, serr := f.Stat()
	h := md5.New()
	_, cerr := io.Copy(h, f)
	f.Close()
	if serr != nil {
		return serr
	}
	if cerr != nil {
		return cerr
	}
	meta := store.Object{Key: p.key, Size: st.Size(), ETag: hex.EncodeToString(h.Sum(nil)), ModTime: time.Now().UTC(), ContentType: contentType(p.key)}
	if old, gerr := p.st.GetObject(p.bucket, p.key); gerr == nil && old.ContentType != "" {
		meta.ContentType = old.ContentType
	}
	return p.st.SaveObjectFile(p.bucket, meta, name)
}

func contentType(key string) string {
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

func (h *handlers) Filecmd(req *sftp.Request) error {
	if req.Method == "Setstat" {
		return nil
	}
	if h.key.ReadOnly {
		return os.ErrPermission
	}
	bucket, key := h.resolve(req.Filepath)
	if !h.allowed(bucket) {
		return os.ErrPermission
	}
	switch strings.ToLower(req.Method) {
	case "mkdir":
		if bucket == "" || key != "" {
			return os.ErrPermission
		}
		_, err := h.st.CreateBucket(bucket)
		return err
	case "rmdir":
		if bucket == "" || key != "" {
			return os.ErrPermission
		}
		return h.st.DeleteBucket(bucket)
	case "remove":
		if bucket == "" || key == "" {
			return os.ErrPermission
		}
		_, err := h.st.DeleteObject(bucket, key)
		return err
	case "rename":
		if bucket == "" || key == "" {
			return os.ErrPermission
		}
		tb, tk := h.resolve(req.Target)
		if tb != bucket || tk == "" || !h.allowed(tb) {
			return os.ErrPermission
		}
		f, meta, err := h.st.OpenObject(bucket, key)
		if err != nil {
			return os.ErrNotExist
		}
		tmp, err := h.st.TempFile()
		if err != nil {
			f.Close()
			return err
		}
		hsh := md5.New()
		n, err := io.Copy(io.MultiWriter(tmp, hsh), f)
		f.Close()
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if err != nil {
			return err
		}
		nm := meta
		nm.Key = tk
		nm.Size = n
		nm.ETag = hex.EncodeToString(hsh.Sum(nil))
		nm.VersionID = ""
		nm.ModTime = time.Now().UTC()
		if err := h.st.SaveObjectFile(bucket, nm, tmpName); err != nil {
			return err
		}
		_, _ = h.st.DeleteObject(bucket, key)
		return nil
	}
	return sftp.ErrSSHFxOpUnsupported
}

func (h *handlers) Filelist(req *sftp.Request) (sftp.ListerAt, error) {
	bucket, key := h.resolve(req.Filepath)
	if !h.allowed(bucket) {
		return nil, os.ErrPermission
	}
	switch req.Method {
	case "List":
		if bucket == "" {
			buckets, err := h.st.ListBuckets()
			if err != nil {
				return nil, err
			}
			out := listerAt{}
			for _, b := range buckets {
				if b.Name == "" || !h.allowed(b.Name) {
					continue
				}
				out = append(out, info{name: b.Name, modTime: b.Created, isDir: true})
			}
			return out, nil
		}
		if _, err := h.st.GetBucket(bucket); err != nil {
			return nil, os.ErrNotExist
		}
		prefix := ""
		if key != "" {
			prefix = strings.TrimSuffix(key, "/") + "/"
		}
		res, err := h.st.ListObjects(bucket, prefix, "", "", 1000)
		if err != nil {
			return nil, err
		}
		out := listerAt{}
		seen := map[string]bool{}
		for _, o := range res.Objects {
			rest := strings.TrimPrefix(o.Key, prefix)
			if rest == "" {
				continue
			}
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				dir := rest[:i]
				if !seen[dir] {
					seen[dir] = true
					out = append(out, info{name: dir, modTime: o.ModTime, isDir: true})
				}
				continue
			}
			out = append(out, info{name: rest, size: o.Size, modTime: o.ModTime})
		}
		return out, nil
	case "Stat":
		if bucket == "" {
			return listerAt{info{name: "/", modTime: time.Now(), isDir: true}}, nil
		}
		if _, err := h.st.GetBucket(bucket); err != nil {
			return nil, os.ErrNotExist
		}
		if key == "" {
			return listerAt{info{name: bucket, modTime: time.Now(), isDir: true}}, nil
		}
		if o, err := h.st.GetObject(bucket, key); err == nil && !o.DeleteMarker {
			return listerAt{info{name: path.Base(key), size: o.Size, modTime: o.ModTime}}, nil
		}
		res, err := h.st.ListObjects(bucket, key+"/", "", "", 1)
		if err == nil && len(res.Objects) > 0 {
			return listerAt{info{name: path.Base(key), modTime: time.Now(), isDir: true}}, nil
		}
		return nil, os.ErrNotExist
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}
