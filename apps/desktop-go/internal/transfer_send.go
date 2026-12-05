package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func HashFileSHA256(filePath string) (int64, string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.CopyBuffer(h, f, make([]byte, 64*1024))
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func SendWithDirectFallback(
	filePath string,
	expectedSize int64,
	transferID string,
	directEndpoints []string,
	directToken string,
	hubBaseURL string,
	hubRelayPath string,
	hubRelayToken string,
) (string, error) {
	if directToken != "" {
		for _, ep := range directEndpoints {
			url := fmt.Sprintf("http://%s/direct/%s", ep, transferID)
			if err := streamFileHTTP(http.MethodPut, url, directToken, filePath, expectedSize, 1500*time.Millisecond); err == nil {
				return "direct_lan", nil
			}
		}
	}

	if err := streamFileHTTP(http.MethodPost, hubBaseURL+hubRelayPath, hubRelayToken, filePath, expectedSize, 5*time.Second); err != nil {
		return "", err
	}
	return "hub_relay", nil
}

func streamFileHTTP(
	method, url, bearerToken, filePath string,
	expectedSize int64,
	dialTimeout time.Duration,
) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() != expectedSize {
		return fmt.Errorf("file size changed on disk before upload")
	}

	dialer := &net.Dialer{Timeout: dialTimeout}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.ResponseHeaderTimeout = 10 * time.Second

	req, err := http.NewRequest(method, url, f)
	if err != nil {
		return err
	}
	req.ContentLength = expectedSize
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	return nil
}
