package webdav

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fnososs/internal/store"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	xwebdav "golang.org/x/net/webdav"
)

type ctxKey struct{}

type Handler struct {
	Store  *store.Store
	Logger *slog.Logger
}

// ServeHTTP authenticates WebDAV requests with S3 API keys (AccessKey as the
// user name, SecretKey as the password), enforces bucket scope/read-only, then
// delegates protocol handling to x/net/webdav.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="fnos-oss"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	key, err := h.Store.GetKey(user)
	if err != nil || !key.Enabled || subtle.ConstantTimeCompare([]byte(key.SecretKey), []byte(pass)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="fnos-oss"`)
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	bucket := firstSegment(r.URL.Path)
	if bucket != "" && !key.AllowsBucket(bucket) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if key.ReadOnly && !isReadMethod(r.Method) {
		http.Error(w, "read-only access key", http.StatusForbidden)
		return
	}
	if bucket != "" && r.Method != "MKCOL" {
		if _, err := h.Store.GetBucket(bucket); err != nil {
			http.Error(w, "bucket not found", http.StatusNotFound)
			return
		}
	}
	ctx := context.WithValue(r.Context(), ctxKey{}, key)
	h2 := &xwebdav.Handler{
		Prefix:     "/",
		FileSystem: &davFS{store: h.Store},
		LockSystem: xwebdav.NewMemLS(),
		Logger: func(*http.Request, error) {
		},
	}
	h2.ServeHTTP(w, r.WithContext(ctx))
}

func isReadMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND":
		return true
	}
	return false
}

func firstSegment(p string) string {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return ""
	}
	b, _, _ := strings.Cut(p, "/")
	return b
}

func keyFrom(ctx context.Context) store.APIKey {
	k, _ := ctx.Value(ctxKey{}).(store.APIKey)
	return k
}

type davFS struct{ store *store.Store }

func splitName(name string) (bucket, key string) {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" {
		return "", ""
	}
	bucket, key, _ = strings.Cut(name, "/")
	return bucket, key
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

func rootInfo() os.FileInfo {
	return info{name: "/", isDir: true, modTime: time.Now().UTC()}
}

func (fs *davFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	bucket, key := splitName(name)
	if bucket == "" {
		return rootInfo(), nil
	}
	if _, err := fs.store.GetBucket(bucket); err != nil {
		return nil, os.ErrNotExist
	}
	if key == "" {
		return info{name: bucket, isDir: true, modTime: time.Now().UTC()}, nil
	}
	if o, err := fs.store.GetObject(bucket, key); err == nil && !o.DeleteMarker {
		return info{name: path.Base(key), size: o.Size, modTime: o.ModTime, isDir: false}, nil
	}
	// Virtual directory if any object lives under key/.
	res, err := fs.store.ListObjects(bucket, key+"/", "", "", 1)
	if err == nil && len(res.Objects) > 0 {
		return info{name: path.Base(key), isDir: true, modTime: time.Now().UTC()}, nil
	}
	return nil, os.ErrNotExist
}

func (fs *davFS) listAll(bucket, prefix string) ([]store.Object, error) {
	var out []store.Object
	after := ""
	for {
		res, err := fs.store.ListObjects(bucket, prefix, "", after, 1000)
		if err != nil {
			return out, err
		}
		out = append(out, res.Objects...)
		if !res.IsTruncated || res.NextMarker == "" || res.NextMarker == after {
			break
		}
		after = res.NextMarker
		if len(out) > 20000 {
			break
		}
	}
	return out, nil
}

func (fs *davFS) entries(ctx context.Context, bucket, prefix string) ([]os.FileInfo, error) {
	if bucket == "" {
		buckets, err := fs.store.ListBuckets()
		if err != nil {
			return nil, err
		}
		key := keyFrom(ctx)
		out := make([]os.FileInfo, 0, len(buckets))
		for _, b := range buckets {
			if key.AccessKey != "" && !key.AllowsBucket(b.Name) {
				continue
			}
			out = append(out, info{name: b.Name, isDir: true, modTime: b.Created})
		}
		return out, nil
	}
	objs, err := fs.listAll(bucket, prefix)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []os.FileInfo{}
	for _, o := range objs {
		if o.DeleteMarker || !strings.HasPrefix(o.Key, prefix) {
			continue
		}
		rest := strings.TrimPrefix(o.Key, prefix)
		if rest == "" {
			continue
		}
		if i := strings.Index(rest, "/"); i >= 0 {
			dirName := rest[:i]
			if !seen[dirName] {
				seen[dirName] = true
				out = append(out, info{name: dirName, isDir: true, modTime: o.ModTime})
			}
			continue
		}
		if !seen[rest] {
			seen[rest] = true
			out = append(out, info{name: rest, size: o.Size, modTime: o.ModTime})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

type dirFile struct {
	entries []os.FileInfo
	off     int
	stat    os.FileInfo
}

func (d *dirFile) Read([]byte) (int, error)  { return 0, io.EOF }
func (d *dirFile) Write([]byte) (int, error) { return 0, os.ErrPermission }
func (d *dirFile) Seek(off int64, whence int) (int64, error) {
	if off == 0 && whence == io.SeekStart {
		d.off = 0
		return 0, nil
	}
	return 0, os.ErrInvalid
}
func (d *dirFile) Close() error               { return nil }
func (d *dirFile) Stat() (os.FileInfo, error) { return d.stat, nil }
func (d *dirFile) Readdir(count int) ([]os.FileInfo, error) {
	if d.off >= len(d.entries) {
		return nil, io.EOF
	}
	if count <= 0 {
		out := d.entries[d.off:]
		d.off = len(d.entries)
		return out, nil
	}
	end := d.off + count
	if end > len(d.entries) {
		end = len(d.entries)
	}
	out := d.entries[d.off:end]
	d.off = end
	return out, nil
}

type readFile struct {
	*os.File
	stat os.FileInfo
}

func (f *readFile) Readdir(int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }
func (f *readFile) Stat() (os.FileInfo, error)         { return f.stat, nil }

type writeFile struct {
	fs     *davFS
	bucket string
	key    string
	tmp    *os.File
	closed bool
}

func (f *writeFile) Read(p []byte) (int, error) {
	return f.tmp.Read(p)
}

func (f *writeFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, os.ErrClosed
	}
	return f.tmp.Write(p)
}

func (f *writeFile) Seek(off int64, whence int) (int64, error) {
	return f.tmp.Seek(off, whence)
}

func (f *writeFile) Readdir(int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }

func (f *writeFile) Stat() (os.FileInfo, error) {
	st, err := f.tmp.Stat()
	if err != nil {
		return nil, err
	}
	return info{name: path.Base(f.key), size: st.Size(), modTime: time.Now().UTC()}, nil
}

func (f *writeFile) Close() error {
	if f.closed {
		return nil
	}
	f.closed = true
	name := f.tmp.Name()
	if _, err := f.tmp.Seek(0, io.SeekStart); err != nil {
		f.tmp.Close()
		os.Remove(name)
		return err
	}
	h := md5.New()
	n, err := io.Copy(h, f.tmp)
	if cerr := f.tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
		return err
	}
	b, err := f.fs.store.GetBucket(f.bucket)
	if err != nil {
		os.Remove(name)
		return err
	}
	_ = b
	meta := store.Object{
		Key: f.key, Size: n, ETag: hex.EncodeToString(h.Sum(nil)),
		ModTime: time.Now().UTC(), StorageClass: "STANDARD",
		ContentType: contentTypeForKey(f.key),
	}
	if old, gerr := f.fs.store.GetObject(f.bucket, f.key); gerr == nil {
		if old.ContentType != "" {
			meta.ContentType = old.ContentType
		}
		meta.SSE = old.SSE
		if old.SSE != "" && b.RootPath != "" {
			meta.SSE = ""
		}
	}
	if err := f.fs.store.SaveObjectFile(f.bucket, meta, name); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

var fallbackContentTypes = map[string]string{
	".txt": "text/plain; charset=utf-8", ".md": "text/markdown; charset=utf-8",
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8",
	".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".json": "application/json", ".xml": "application/xml", ".csv": "text/csv; charset=utf-8",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".svg": "image/svg+xml", ".pdf": "application/pdf",
	".zip": "application/zip", ".gz": "application/gzip", ".mp4": "video/mp4", ".mp3": "audio/mpeg",
}

func contentTypeForKey(key string) string {
	ext := strings.ToLower(path.Ext(key))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if ct, ok := fallbackContentTypes[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

func (fs *davFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (xwebdav.File, error) {
	bucket, key := splitName(name)
	if bucket == "" {
		if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
			return nil, os.ErrPermission
		}
		entries, err := fs.entries(ctx, "", "")
		if err != nil {
			return nil, err
		}
		return &dirFile{entries: entries, stat: rootInfo()}, nil
	}
	keyscope := keyFrom(ctx)
	if keyscope.AccessKey != "" && !keyscope.AllowsBucket(bucket) {
		return nil, os.ErrPermission
	}
	if _, err := fs.store.GetBucket(bucket); err != nil {
		return nil, os.ErrNotExist
	}
	write := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0
	if write {
		if key == "" {
			return nil, os.ErrInvalid
		}
		tmp, err := fs.store.TempFile()
		if err != nil {
			return nil, err
		}
		// O_RDWR without truncation preserves existing content.
		if flag&(os.O_TRUNC|os.O_CREATE) == 0 || (flag&os.O_RDWR != 0 && flag&os.O_TRUNC == 0) {
			if f, _, gerr := fs.store.OpenObject(bucket, key); gerr == nil {
				_, _ = io.Copy(tmp, f)
				f.Close()
				_, _ = tmp.Seek(0, io.SeekEnd)
			}
		}
		if flag&os.O_APPEND != 0 {
			_, _ = tmp.Seek(0, io.SeekEnd)
		}
		return &writeFile{fs: fs, bucket: bucket, key: key, tmp: tmp}, nil
	}
	if key == "" {
		entries, err := fs.entries(ctx, bucket, "")
		if err != nil {
			return nil, err
		}
		return &dirFile{entries: entries, stat: info{name: bucket, isDir: true}}, nil
	}
	if f, o, err := fs.store.OpenObject(bucket, key); err == nil {
		return &readFile{File: f, stat: info{name: path.Base(key), size: o.Size, modTime: o.ModTime}}, nil
	}
	entries, err := fs.entries(ctx, bucket, key+"/")
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		return &dirFile{entries: entries, stat: info{name: path.Base(key), isDir: true}}, nil
	}
	return nil, os.ErrNotExist
}

func (fs *davFS) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	bucket, key := splitName(name)
	if bucket == "" {
		return os.ErrExist
	}
	if key == "" {
		if _, err := fs.store.GetBucket(bucket); err == nil {
			return os.ErrExist
		}
		_, err := fs.store.CreateBucket(bucket)
		return err
	}
	// Object-store directories are implicit. Reject if a file occupies the path.
	if _, err := fs.store.GetObject(bucket, key); err == nil {
		return os.ErrExist
	}
	return nil
}

func (fs *davFS) RemoveAll(ctx context.Context, name string) error {
	bucket, key := splitName(name)
	if bucket == "" {
		return os.ErrPermission
	}
	if key == "" {
		return fs.store.DeleteBucket(bucket)
	}
	if deleted, err := fs.store.DeleteObject(bucket, key); err == nil && deleted {
		return nil
	}
	objs, err := fs.listAll(bucket, key+"/")
	if err != nil {
		return err
	}
	if len(objs) == 0 {
		return os.ErrNotExist
	}
	for _, o := range objs {
		if _, err := fs.store.DeleteObject(bucket, o.Key); err != nil {
			return err
		}
	}
	return nil
}

func (fs *davFS) Rename(ctx context.Context, oldName, newName string) error {
	ob, ok := splitName(oldName)
	nb, nk := splitName(newName)
	if ob == "" || nb == "" || nk == "" {
		return os.ErrPermission
	}
	key := keyFrom(ctx)
	if key.AccessKey != "" && (!key.AllowsBucket(ob) || !key.AllowsBucket(nb)) {
		return os.ErrPermission
	}
	if _, err := fs.store.GetBucket(nb); err != nil {
		return os.ErrNotExist
	}
	copyOne := func(srcKey, dstKey string) error {
		f, meta, err := fs.store.OpenObject(ob, srcKey)
		if err != nil {
			return err
		}
		defer f.Close()
		tmp, err := fs.store.TempFile()
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		h := md5.New()
		n, err := io.Copy(io.MultiWriter(tmp, h), f)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		nm := store.Object{
			Key: dstKey, Size: n, ETag: hex.EncodeToString(h.Sum(nil)), ModTime: time.Now().UTC(),
			ContentType: meta.ContentType, StorageClass: "STANDARD", Headers: meta.Headers,
			UserMeta: meta.UserMeta, SSE: meta.SSE, Tags: meta.Tags,
		}
		return fs.store.SaveObjectFile(nb, nm, tmpName)
	}
	if _, err := fs.store.GetObject(ob, ok); err == nil {
		if err := copyOne(ok, nk); err != nil {
			return err
		}
		_, err := fs.store.DeleteObject(ob, ok)
		return err
	}
	objs, err := fs.listAll(ob, ok+"/")
	if err != nil {
		return err
	}
	if len(objs) == 0 {
		return os.ErrNotExist
	}
	for _, o := range objs {
		dst := nk + strings.TrimPrefix(o.Key, ok)
		if err := copyOne(o.Key, dst); err != nil {
			return err
		}
	}
	for _, o := range objs {
		if _, err := fs.store.DeleteObject(ob, o.Key); err != nil {
			return err
		}
	}
	return nil
}

var _ = errors.Is
