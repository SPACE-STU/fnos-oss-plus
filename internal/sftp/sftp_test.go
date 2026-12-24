package sftp

import (
	"io"
	"net"
	"testing"

	"fnososs/internal/store"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestSFTPGatewayOperations(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := st.CreateKeyScoped("sftp", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBucket("sftpb"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &Server{Store: st}
	go srv.Serve(ln)

	conn, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            key.AccessKey,
		Auth:            []ssh.AuthMethod{ssh.Password(key.SecretKey)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, err := sftp.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	f, err := c.Create("/sftpb/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello sftp")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	rf, err := c.Open("/sftpb/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rf)
	rf.Close()
	if err != nil || string(data) != "hello sftp" {
		t.Fatalf("read=%q err=%v", data, err)
	}
	entries, err := c.ReadDir("/sftpb")
	if err != nil || len(entries) != 1 || entries[0].Name() != "hello.txt" {
		t.Fatalf("readdir=%v err=%v", entries, err)
	}
	fi, err := c.Stat("/sftpb/hello.txt")
	if err != nil || fi.Size() != 10 {
		t.Fatalf("stat=%v err=%v", fi, err)
	}
	if err := c.Remove("/sftpb/hello.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stat("/sftpb/hello.txt"); err == nil {
		t.Fatal("expected stat error after remove")
	}
}
