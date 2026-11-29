package journal

import (
	"net"
	"path/filepath"
	"testing"
)

func TestSendWritesTheNativeFormat(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "j")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := send(socket, Err, "start failed:\nno such unit", map[string]string{"HOMELAB_STACK": "samba"}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	n, err := l.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	want := "MESSAGE\n\x1a\x00\x00\x00\x00\x00\x00\x00start failed:\nno such unit\nPRIORITY=3\nHOMELAB_STACK=samba\n"
	if got := string(buf[:n]); got != want {
		t.Errorf("entry = %q\nwant    %q", got, want)
	}
}

func TestSendFailsWithoutJournald(t *testing.T) {
	t.Parallel()
	if err := send(filepath.Join(t.TempDir(), "none"), Info, "x", nil); err == nil {
		t.Error("no error without a socket")
	}
}
