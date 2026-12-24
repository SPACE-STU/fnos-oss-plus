package store

import (
	"os"
	"testing"
)

func TestErasureEncodeOpenAndHeal(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	settings := DefaultSettings()
	settings.ErasureParity = 1
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBucket("ecb"); err != nil {
		t.Fatal(err)
	}
	tmp, _ := st.TempFile()
	payload := "erasure-coded-payload-0123456789"
	tmp.WriteString(payload)
	tmp.Close()
	if err := st.SaveObjectFile("ecb", Object{Key: "a.txt", Size: int64(len(payload))}, tmp.Name()); err != nil {
		t.Fatal(err)
	}
	o, err := st.GetObject("ecb", "a.txt")
	if err != nil || !o.Erasure {
		t.Fatalf("erasure flag missing: %+v err=%v", o, err)
	}
	base := st.blobPath("ecb", "a.txt")
	paths := erasureShardPaths(base)
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing shard %s: %v", p, err)
		}
	}
	// Remove the primary blob: OpenObject reconstructs from shards.
	if err := os.Remove(base); err != nil {
		t.Fatal(err)
	}
	f, _, err := st.OpenObject("ecb", "a.txt")
	if err != nil {
		t.Fatalf("open reconstructed: %v", err)
	}
	buf := make([]byte, 128)
	n, _ := f.Read(buf)
	f.Close()
	if string(buf[:n]) != payload {
		t.Fatalf("reconstructed mismatch: %q", string(buf[:n]))
	}
	// Remove a data shard too: parity + remaining shard still reconstructs.
	_ = os.Remove(base)
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	f2, _, err := st.OpenObject("ecb", "a.txt")
	if err != nil {
		t.Fatalf("open with missing shard: %v", err)
	}
	n2, _ := f2.Read(buf)
	f2.Close()
	if string(buf[:n2]) != payload {
		t.Fatalf("shard reconstruction mismatch: %q", string(buf[:n2]))
	}
	// Heal repairs primary and shards.
	repaired, err := st.HealErasure()
	if err != nil || repaired == 0 {
		t.Fatalf("heal: repaired=%d err=%v", repaired, err)
	}
	for _, p := range append([]string{base}, paths[:]...) {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("not healed %s: %v", p, err)
		}
	}
}
