package ftp

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"fnososs/internal/store"
)

type ftpClient struct {
	t    *testing.T
	conn net.Conn
	rw   *bufio.ReadWriter
}

func dialFTP(t *testing.T, addr string) *ftpClient {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return &ftpClient{t: t, conn: conn, rw: bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))}
}

func (c *ftpClient) readCode() (int, string) {
	line, err := c.rw.ReadString('\n')
	if err != nil {
		c.t.Fatal(err)
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) < 3 {
		c.t.Fatalf("bad reply %q", line)
	}
	code, _ := strconv.Atoi(line[:3])
	return code, line
}

func (c *ftpClient) cmd(format string, args ...any) (int, string) {
	fmt.Fprintf(c.rw, format+"\r\n", args...)
	c.rw.Flush()
	return c.readCode()
}

func (c *ftpClient) pasv() net.Conn {
	code, line := c.cmd("PASV")
	if code != 227 {
		c.t.Fatalf("PASV failed: %s", line)
	}
	start := strings.IndexByte(line, '(')
	end := strings.IndexByte(line, ')')
	parts := strings.Split(line[start+1:end], ",")
	p1, _ := strconv.Atoi(parts[4])
	p2, _ := strconv.Atoi(parts[5])
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p1*256+p2), 3*time.Second)
	if err != nil {
		c.t.Fatal(err)
	}
	return conn
}

func TestFTPGatewayOperations(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := st.CreateKeyScoped("ftp", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBucket("ftpb"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &Server{Store: st}
	go srv.Serve(ln)
	addr := ln.Addr().String()

	c := dialFTP(t, addr)
	defer c.conn.Close()
	if code, _ := c.readCode(); code != 220 {
		t.Fatalf("greeting code=%d", code)
	}
	if code, _ := c.cmd("USER %s", key.AccessKey); code != 331 {
		t.Fatalf("USER code=%d", code)
	}
	if code, _ := c.cmd("PASS %s", key.SecretKey); code != 230 {
		t.Fatalf("PASS code=%d", code)
	}
	if code, _ := c.cmd("PWD"); code != 257 {
		t.Fatalf("PWD code=%d", code)
	}
	if code, _ := c.cmd("CWD /ftpb"); code != 250 {
		t.Fatalf("CWD code=%d", code)
	}
	// STOR
	data := c.pasv()
	if code, line := c.cmd("STOR hello.txt"); code != 150 {
		t.Fatalf("STOR code=%d %s", code, line)
	}
	data.Write([]byte("hello ftp"))
	data.Close()
	if code, line := c.readCode(); code != 226 {
		t.Fatalf("STOR finish code=%d %s", code, line)
	}
	if code, line := c.cmd("SIZE hello.txt"); code != 213 || !strings.Contains(line, "9") {
		t.Fatalf("SIZE code=%d %s", code, line)
	}
	// RETR
	data = c.pasv()
	if code, line := c.cmd("RETR hello.txt"); code != 150 {
		t.Fatalf("RETR code=%d %s", code, line)
	}
	buf := make([]byte, 64)
	n, _ := data.Read(buf)
	data.Close()
	if string(buf[:n]) != "hello ftp" {
		t.Fatalf("RETR body=%q", buf[:n])
	}
	if code, _ := c.readCode(); code != 226 {
		t.Fatalf("RETR finish code=%d", code)
	}
	// LIST
	data = c.pasv()
	if code, _ := c.cmd("LIST"); code != 150 {
		t.Fatalf("LIST code=%d", code)
	}
	out, _ := bufio.NewReader(data).ReadString('\n')
	data.Close()
	if !strings.Contains(out, "hello.txt") {
		t.Fatalf("LIST out=%q", out)
	}
	c.readCode()
	if code, _ := c.cmd("DELE hello.txt"); code != 250 {
		t.Fatalf("DELE code=%d", code)
	}
	// read-only key
	ro, err := st.CreateKeyScoped("ftp-ro", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	c2 := dialFTP(t, addr)
	defer c2.conn.Close()
	c2.readCode()
	c2.cmd("USER %s", ro.AccessKey)
	c2.cmd("PASS %s", ro.SecretKey)
	if code, _ := c2.cmd("DELE /ftpb/x"); code != 550 {
		t.Fatalf("read-only DELE code=%d", code)
	}
}
