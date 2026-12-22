package backup

import (
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestSentBytesCountsThisProcess(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	const size = 3 << 20
	got := make(chan int64, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		n, _ := io.CopyN(io.Discard, c, size)
		got <- n
		io.Copy(io.Discard, c)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	before, err := sentBytes(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	<-got
	// The last acknowledgement may be delayed.
	time.Sleep(200 * time.Millisecond)
	after, err := sentBytes(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	var sent uint64
	for id, n := range after {
		sent += n - before[id]
	}
	if sent != size {
		t.Errorf("counted %d bytes, sent %d", sent, size)
	}
}
