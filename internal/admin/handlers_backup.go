package admin

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// handleBackup streams a downloadable backup. scope=meta is the consistent
// bbolt snapshot alone (a few hundred KB, enough to recover buckets and keys);
// scope=full adds every stored object and pending upload.
//
// Buckets bound to a user folder are not included: their files live outside the
// data volume and already belong to the user, so they are backed up as folders.
func (a *Admin) handleBackup(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "full"
	}
	stamp := time.Now().Format("20060102-150405")

	switch scope {
	case "meta":
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "fnos-oss-meta-" + stamp + ".db"}))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = a.Store.WriteSnapshot(w)
		return
	case "full":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scope 只能是 meta 或 full。"})
		return
	}

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "fnos-oss-backup-" + stamp + ".tar.gz"}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	gz := gzip.NewWriter(w)
	defer gz.Close()
	tw := tar.NewWriter(gz)

	// The snapshot has no known length up front, so buffer it once. meta.db is
	// small; object blobs are streamed straight from disk.
	snap, err := os.CreateTemp("", "fnos-oss-meta-*.db")
	if err != nil {
		return
	}
	defer os.Remove(snap.Name())
	if err := a.Store.WriteSnapshot(snap); err != nil {
		snap.Close()
		return
	}
	info, err := snap.Stat()
	if err != nil {
		snap.Close()
		return
	}
	if _, err := snap.Seek(0, io.SeekStart); err != nil {
		snap.Close()
		return
	}
	err = addTarFile(tw, "meta.db", info.Size(), info.ModTime(), snap)
	snap.Close()
	if err != nil {
		return
	}

	root := a.Store.DataDir()
	for _, dir := range []string{"objects", "uploads"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			name := filepath.ToSlash(rel)
			if d.IsDir() {
				_ = tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Now()})
				return nil
			}
			// Objects are installed by rename, so a file that disappears here
			// was deleted mid-backup; skipping it keeps the archive readable.
			f, oerr := os.Open(p)
			if oerr != nil {
				return nil
			}
			st, serr := f.Stat()
			if serr != nil {
				f.Close()
				return nil
			}
			_ = addTarFile(tw, name, st.Size(), st.ModTime(), f)
			f.Close()
			return nil
		})
	}

	if err := tw.Close(); err != nil {
		return
	}
	_ = gz.Close()
}

func addTarFile(tw *tar.Writer, name string, size int64, mod time.Time, body io.Reader) error {
	h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: size, ModTime: mod}
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	_, err := io.Copy(tw, body)
	return err
}
