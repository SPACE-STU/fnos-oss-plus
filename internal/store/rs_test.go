package store

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testErasureSettings(token string, nodes []string) Settings {
	st := DefaultSettings()
	st.ErasureParity = 1
	st.ErasureMode = "rs"
	st.ErasureDataShards = 4
	st.ErasureParityShards = 2
	st.ErasureNodes = nodes
	st.ErasureToken = token
	return st
}

func TestReedSolomonDistributedShardsAndBitrotHeal(t *testing.T) {
	primary := newTestStore(t)
	n1 := newTestStore(t)
	n2 := newTestStore(t)
	srv1 := httptest.NewServer(http.HandlerFunc(n1.ServeShardHTTP))
	defer srv1.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(n2.ServeShardHTTP))
	defer srv2.Close()
	settings := testErasureSettings("cluster-secret", []string{srv1.URL, srv2.URL})
	for _, st := range []*Store{primary, n1, n2} {
		if err := st.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := primary.CreateBucket("rsb"); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("distributed-erasure-payload-"), 2000)
	tmp, err := primary.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.Write(payload); err != nil {
		t.Fatal(err)
	}
	tmp.Close()
	meta := Object{Key: "big.bin", Size: int64(len(payload)), ETag: "e", ModTime: time.Now().UTC(), ContentType: "application/octet-stream"}
	if err := primary.SaveObjectFile("rsb", meta, tmp.Name()); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(primary.blobPath("rsb", "big.bin")); !os.IsNotExist(err) {
		t.Fatalf("primary blob should be removed after RS encode (err=%v)", err)
	}
	saved, err := primary.GetObject("rsb", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	if saved.ErasureScheme != "rs" || saved.ErasureK != 4 || saved.ErasureM != 2 || saved.ErasureID == "" {
		t.Fatalf("unexpected erasure metadata: %+v", saved)
	}
	if saved.ErasureEncSize != int64(len(payload)) {
		t.Fatalf("enc size=%d want %d", saved.ErasureEncSize, len(payload))
	}
	// Verify shards were distributed to the remote nodes.
	id := saved.ErasureID
	for idx, node := range []*Store{n1, n2} {
		_ = idx
		entries, _ := os.ReadDir(node.rsRemoteDir(id))
		if len(entries) == 0 {
			t.Fatalf("node %d received no shards", idx+1)
		}
	}
	// Local node holds shards 0,3 (placement i%3==0); remote1 gets 1,4, remote2 gets 2,5.
	if _, err := os.Stat(primary.rsLocalShard(id, 0)); err != nil {
		t.Fatalf("local shard 0 missing: %v", err)
	}
	// Full read round-trip.
	f, got, err := primary.OpenObject("rsb", "big.bin")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(data, payload) || got.Key != "big.bin" {
		t.Fatalf("round-trip content mismatch len=%d want=%d", len(data), len(payload))
	}
	// Inject bitrot into a local shard and delete a remote shard.
	localShard := primary.rsLocalShard(id, 0)
	orig, _ := os.ReadFile(localShard)
	corrupt := append([]byte(nil), orig...)
	corrupt[len(corrupt)/2] ^= 0xff
	if err := os.WriteFile(localShard, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	remoteShard := filepath.Join(n1.rsRemoteDir(id), "s1")
	remoteOrig, _ := os.ReadFile(remoteShard)
	if err := os.Remove(remoteShard); err != nil {
		t.Fatalf("remove remote shard: %v", err)
	}
	// Open must succeed using only the 4 good shards.
	f, _, err = primary.OpenObject("rsb", "big.bin")
	if err != nil {
		t.Fatalf("open with corrupt/missing shards: %v", err)
	}
	data, _ = io.ReadAll(f)
	f.Close()
	if !bytes.Equal(data, payload) {
		t.Fatal("reconstructed data mismatch under bitrot")
	}
	// Heal must repair both the corrupt local shard and the missing remote shard.
	healed, err := primary.HealErasure()
	if err != nil || healed < 1 {
		t.Fatalf("heal: healed=%d err=%v", healed, err)
	}
	restored, err := os.ReadFile(localShard)
	if err != nil || !bytes.Equal(restored, orig) {
		t.Fatalf("local shard not restored (err=%v)", err)
	}
	restoredRemote, err := os.ReadFile(remoteShard)
	if err != nil || !bytes.Equal(restoredRemote, remoteOrig) {
		t.Fatalf("remote shard not restored (err=%v)", err)
	}
}

func TestReedSolomonLocalOnlyAndDeleteCleanup(t *testing.T) {
	primary := newTestStore(t)
	settings := testErasureSettings("", nil)
	if err := primary.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := primary.CreateBucket("rsl"); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("local-rs-data-"), 300)
	tmp, _ := primary.TempFile()
	tmp.Write(payload)
	tmp.Close()
	meta := Object{Key: "a.dat", Size: int64(len(payload)), ETag: "e", ModTime: time.Now().UTC()}
	if err := primary.SaveObjectFile("rsl", meta, tmp.Name()); err != nil {
		t.Fatalf("save: %v", err)
	}
	saved, _ := primary.GetObject("rsl", "a.dat")
	if _, err := os.Stat(primary.rsLocalDir(saved.ErasureID)); err != nil {
		t.Fatalf("local RS shards missing: %v", err)
	}
	f, _, err := primary.OpenObject("rsl", "a.dat")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(data, payload) {
		t.Fatal("local RS round-trip mismatch")
	}
	if _, err := primary.DeleteObject("rsl", "a.dat"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(primary.rsLocalDir(saved.ErasureID)); !os.IsNotExist(err) {
		t.Fatalf("local shards not cleaned after delete (err=%v)", err)
	}
}
