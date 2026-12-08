package internal

import (
	"net"
	"strings"
	"testing"
)

func TestListenWebDAVFallsBackWhenPreferredBusy(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to bind test listener: %v", err)
	}
	defer occupied.Close()

	ln, urlStr, err := ListenWebDAV(occupied.Addr().String())
	if err != nil {
		t.Fatalf("ListenWebDAV failed: %v", err)
	}
	defer ln.Close()

	if ln.Addr().String() == occupied.Addr().String() {
		t.Fatalf("expected fallback port, got occupied address %s", ln.Addr().String())
	}
	if !strings.HasPrefix(urlStr, "webdav://127.0.0.1:") || !strings.HasSuffix(urlStr, "/") {
		t.Fatalf("unexpected webdav URL: %s", urlStr)
	}
}
