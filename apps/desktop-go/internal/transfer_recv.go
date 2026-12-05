package internal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type DirectReceiverTicket struct {
	Endpoints []string
	Token     string
	DoneCh    <-chan error
}

// SpawnDirectReceiver binds an ephemeral port (0.0.0.0:0) accepting a single authenticated
// PUT /direct/{transferID} upload, verifying exact byteSize and expectedSHA256 before saving.
func SpawnDirectReceiver(
	transferID string,
	rawFileName string,
	expectedSize int64,
	expectedSHA256 string,
	destDir string,
) (*DirectReceiverTicket, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port

	var tokRaw [16]byte
	if _, err := rand.Read(tokRaw[:]); err != nil {
		_ = ln.Close()
		return nil, err
	}
	token := hex.EncodeToString(tokRaw[:])

	safeName := sanitizeFileName(rawFileName)
	partPath := filepath.Join(destDir, fmt.Sprintf(".%s.%s.part", transferID, safeName))
	finalPath := uniqueDestPath(destDir, safeName)

	doneCh := make(chan error, 1)
	var once sync.Once
	finish := func(resErr error) {
		once.Do(func() {
			doneCh <- resErr
			close(doneCh)
		})
	}

	mux := http.NewServeMux()
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	mux.HandleFunc("PUT /direct/"+transferID, func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if auth == "" || auth != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		err := streamVerifiedToDisk(r.Body, partPath, finalPath, expectedSize, expectedSHA256)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			finish(err)
		} else {
			w.WriteHeader(http.StatusCreated)
			finish(nil)
		}

		go func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
		}()
	})

	go func() {
		// Automatically close listener if sender never connects within 15s (falls back to HubRelay)
		timer := time.AfterFunc(15*time.Second, func() {
			_ = os.Remove(partPath)
			finish(fmt.Errorf("direct receive timed out"))
			_ = srv.Close()
		})
		defer timer.Stop()

		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			finish(err)
		}
	}()

	return &DirectReceiverTicket{
		Endpoints: collectLanCandidates(port),
		Token:     token,
		DoneCh:    doneCh,
	}, nil
}

// DownloadFromHubRelay fetches a staged payload over HTTP GET when DirectLan was unreachable.
func DownloadFromHubRelay(
	hubBaseURL string,
	relayPath string,
	relayToken string,
	transferID string,
	rawFileName string,
	expectedSize int64,
	expectedSHA256 string,
	destDir string,
) (string, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodGet, hubBaseURL+relayPath, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+relayToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("hub relay download failed: HTTP %d", resp.StatusCode)
	}

	safeName := sanitizeFileName(rawFileName)
	partPath := filepath.Join(destDir, fmt.Sprintf(".%s.%s.part", transferID, safeName))
	finalPath := uniqueDestPath(destDir, safeName)

	if err := streamVerifiedToDisk(resp.Body, partPath, finalPath, expectedSize, expectedSHA256); err != nil {
		return "", err
	}
	return finalPath, nil
}

func streamVerifiedToDisk(
	src io.Reader,
	partPath string,
	finalPath string,
	expectedSize int64,
	expectedSHA256 string,
) error {
	out, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}

	cleanup := func(cause error) error {
		_ = out.Close()
		_ = os.Remove(partPath)
		return cause
	}

	hasher := sha256.New()
	limited := io.LimitReader(src, expectedSize+1)
	written, err := io.CopyBuffer(io.MultiWriter(out, hasher), limited, make([]byte, 64*1024))
	if err != nil {
		return cleanup(err)
	}
	if written != expectedSize {
		return cleanup(fmt.Errorf("byte count mismatch: expected %d, got %d", expectedSize, written))
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualSHA, expectedSHA256) {
		return cleanup(fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedSHA256, actualSHA))
	}

	if err := out.Sync(); err != nil {
		return cleanup(err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	return os.Rename(partPath, finalPath)
}

func collectLanCandidates(port int) []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(iface.Name)
		if strings.HasPrefix(lower, "docker") || strings.HasPrefix(lower, "br-") ||
			strings.HasPrefix(lower, "veth") || strings.HasPrefix(lower, "virbr") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() {
				continue
			}
			if v4 := ipNet.IP.To4(); v4 != nil {
				out = append(out, net.JoinHostPort(v4.String(), fmt.Sprintf("%d", port)))
			}
		}
	}
	return out
}

func sanitizeFileName(raw string) string {
	base := filepath.Base(strings.ReplaceAll(raw, "\\", "/"))
	clean := strings.Map(func(r rune) rune {
		if r < 32 || r == '/' || r == '\\' || r == ':' {
			return -1
		}
		return r
	}, base)
	if clean == "" || clean == "." || clean == ".." {
		return "unnamed_transfer.bin"
	}
	return clean
}

func uniqueDestPath(dir, safeName string) string {
	candidate := filepath.Join(dir, safeName)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(safeName)
	stem := strings.TrimSuffix(safeName, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%d-%s", time.Now().UnixNano(), safeName))
}
