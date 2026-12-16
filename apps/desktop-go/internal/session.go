package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
)

type WireEnvelope struct {
	Version struct {
		Major int `json:"major"`
		Minor int `json:"minor"`
	} `json:"version"`
	Payload struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data,omitempty"`
	} `json:"payload"`
}

type PendingOutbound struct {
	FilePath        string
	ByteSize        int64
	DirectEndpoints []string
	DirectToken     string
}

type PendingInbound struct {
	FileName  string
	ByteSize  int64
	SHA256Hex string
	DestDir   string
}

type DaemonSession struct {
	Keypair     *LocalKeypair
	DisplayName string
	BinaryPath  string
	HubBaseURL  string
	Profile     string
	WebDAVURL   string

	mu            sync.Mutex
	conn          *websocket.Conn
	trustedPeers  map[string]bool
	outbound      map[string]*PendingOutbound
	inbound       map[string]*PendingInbound
	pendingBrowse map[string]chan ListDirResponse
	fileWaiters   map[string]chan string
	LocalIP       net.IP
}

func (s *DaemonSession) RunLoop(ctx context.Context, wsURL string, inviteToken string) error {
	var dialOpts *websocket.DialOptions
	if s.LocalIP != nil {
		dialer := &net.Dialer{
			Timeout:   10 * time.Second,
			LocalAddr: &net.TCPAddr{IP: s.LocalIP},
		}
		dialOpts = &websocket.DialOptions{
			HTTPClient: &http.Client{
				Transport: &http.Transport{DialContext: dialer.DialContext},
			},
		}
	}
	conn, _, err := websocket.Dial(ctx, wsURL, dialOpts)
	if err != nil {
		return err
	}
	defer conn.CloseNow()

	s.mu.Lock()
	s.conn = conn
	if s.trustedPeers == nil {
		s.trustedPeers = make(map[string]bool)
	}
	if s.outbound == nil {
		s.outbound = make(map[string]*PendingOutbound)
	}
	if s.inbound == nil {
		s.inbound = make(map[string]*PendingInbound)
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if s.conn == conn {
			s.conn = nil
		}
		s.trustedPeers = make(map[string]bool)
		s.mu.Unlock()
		_ = SaveCachedPeers(s.Profile, s.Keypair.DeviceID.String(), nil)
		_ = SyncDolphinMenuProfile(s.Keypair.DeviceID.String(), nil, s.BinaryPath, s.Profile)
	}()

	if err := s.sendMsg(ctx, conn, "hello", map[string]any{
		"device_id":      s.Keypair.DeviceID.String(),
		"display_name":   s.DisplayName,
		"platform":       "desktop",
		"public_key_hex": s.Keypair.PublicKeyHex(),
	}); err != nil {
		return err
	}

	pingCtx, cancelPing := context.WithCancel(ctx)
	defer cancelPing()
	go s.pingLoop(pingCtx, conn)

	for {
		var env WireEnvelope
		if err := wsjson.Read(ctx, conn, &env); err != nil {
			return err
		}

		switch env.Payload.Type {
		case "auth_challenge":
			var ch struct {
				NonceHex        string `json:"nonce_hex"`
				HubPublicKeyHex string `json:"hub_public_key_hex"`
			}
			if err := json.Unmarshal(env.Payload.Data, &ch); err != nil {
				return err
			}
			sig, err := s.Keypair.SignChallenge(ch.NonceHex, ch.HubPublicKeyHex)
			if err != nil {
				return err
			}
			var tokPtr *string
			if inviteToken != "" {
				tok := inviteToken
				tokPtr = &tok
				inviteToken = ""
			}
			if err := s.sendMsg(ctx, conn, "auth_response", map[string]any{
				"signature_hex": sig,
				"invite_token":  tokPtr,
			}); err != nil {
				return err
			}

		case "welcome":
			var w struct {
				HubName    string        `json:"hub_name"`
				TrustState string        `json:"trust_state"`
				Devices    []PeerSummary `json:"devices"`
			}
			if err := json.Unmarshal(env.Payload.Data, &w); err == nil {
				s.updateTrustedPeers(w.Devices)
				_ = SaveCachedPeers(s.Profile, s.Keypair.DeviceID.String(), w.Devices)
				_ = SyncDolphinMenuProfileWithWebDAV(s.Keypair.DeviceID.String(), w.Devices, s.BinaryPath, s.Profile, s.WebDAVURL)
			}

		case "transfer_offer":
			var offer struct {
				TransferID  string `json:"transfer_id"`
				SenderID    string `json:"sender_id"`
				RecipientID string `json:"recipient_id"`
				FileName    string `json:"file_name"`
				ByteSize    int64  `json:"byte_size"`
				SHA256Hex   string `json:"sha256_hex"`
			}
			if err := json.Unmarshal(env.Payload.Data, &offer); err != nil {
				continue
			}
			if !s.isTrustedPeer(offer.SenderID) {
				_ = s.sendMsg(ctx, conn, "transfer_decision", map[string]any{
					"transfer_id": offer.TransferID,
					"accepted":    false,
				})
				continue
			}

			destDir := EffectiveReceiveDir(s.Profile)
			ticket, err := SpawnDirectReceiver(
				offer.TransferID,
				offer.FileName,
				offer.ByteSize,
				offer.SHA256Hex,
				destDir,
				s.LocalIP,
			)
			if err != nil {
				continue
			}

			s.mu.Lock()
			s.inbound[offer.TransferID] = &PendingInbound{
				FileName:  offer.FileName,
				ByteSize:  offer.ByteSize,
				SHA256Hex: offer.SHA256Hex,
				DestDir:   destDir,
			}
			s.mu.Unlock()

			go func(tid, fname, dir string, done <-chan error) {
				if err := <-done; err == nil {
					s.mu.Lock()
					delete(s.inbound, tid)
					s.mu.Unlock()
					savedPath := filepath.Join(dir, sanitizeFileName(fname))
					s.notifyFileReady(fname, savedPath)
					NotifyDesktopFile("File Received", fmt.Sprintf("%s saved to %s", fname, dir), savedPath)
				}
			}(offer.TransferID, offer.FileName, destDir, ticket.DoneCh)

			var directPayload any
			if len(ticket.Endpoints) > 0 && ticket.Token != "" {
				directPayload = map[string]any{
					"candidates":   ticket.Endpoints,
					"direct_token": ticket.Token,
				}
			}
			_ = s.sendMsg(ctx, conn, "transfer_decision", map[string]any{
				"transfer_id":     offer.TransferID,
				"accepted":        true,
				"direct_endpoint": directPayload,
			})

		case "transfer_decision":
			var dec struct {
				TransferID     string `json:"transfer_id"`
				Accepted       bool   `json:"accepted"`
				DirectEndpoint *struct {
					Candidates  []string `json:"candidates"`
					DirectToken string   `json:"direct_token"`
				} `json:"direct_endpoint"`
			}
			if err := json.Unmarshal(env.Payload.Data, &dec); err == nil {
				s.mu.Lock()
				if item, ok := s.outbound[dec.TransferID]; ok {
					if !dec.Accepted {
						delete(s.outbound, dec.TransferID)
						NotifyDesktop("Transfer Declined", filepath.Base(item.FilePath))
					} else if dec.DirectEndpoint != nil {
						item.DirectEndpoints = dec.DirectEndpoint.Candidates
						item.DirectToken = dec.DirectEndpoint.DirectToken
					}
				}
				s.mu.Unlock()
			}

		case "list_dir_request":
			var req ListDirRequest
			if err := json.Unmarshal(env.Payload.Data, &req); err != nil {
				continue
			}
			resp := ListDirResponse{
				RequestID:      req.RequestID,
				RequesterID:    req.RequesterID,
				TargetDeviceID: s.Keypair.DeviceID.String(),
				Path:           req.Path,
			}
			if !s.isTrustedPeer(req.RequesterID) || BrowseDisabled(s.Profile) {
				resp.Error = "unauthorized"
			} else {
				cleanRel, entries, err := ListSharedDirectory(BrowseRoot(s.Profile), req.Path)
				if err != nil {
					resp.Error = err.Error()
				} else {
					resp.Path = cleanRel
					resp.Entries = entries
				}
			}
			_ = s.sendMsg(ctx, conn, "list_dir_response", resp)

		case "pull_file_request":
			var req PullFileRequest
			if err := json.Unmarshal(env.Payload.Data, &req); err != nil {
				continue
			}
			if !s.isTrustedPeer(req.RequesterID) || BrowseDisabled(s.Profile) {
				continue
			}
			_, absPath, err := ResolveSafePath(BrowseRoot(s.Profile), req.Path)
			if err != nil {
				continue
			}
			_ = s.QueueFileSend(ctx, req.RequesterID, absPath)

		case "list_dir_response":
			var resp ListDirResponse
			if err := json.Unmarshal(env.Payload.Data, &resp); err != nil {
				continue
			}
			s.mu.Lock()
			ch := s.pendingBrowse[resp.RequestID]
			if ch != nil {
				delete(s.pendingBrowse, resp.RequestID)
			}
			s.mu.Unlock()
			if ch != nil {
				ch <- resp
			}

		case "transfer_ready":
			var ready struct {
				TransferID string `json:"transfer_id"`
				RelayPath  string `json:"relay_path"`
				RelayToken string `json:"relay_token"`
			}
			if err := json.Unmarshal(env.Payload.Data, &ready); err != nil {
				continue
			}

			if strings.HasSuffix(ready.RelayPath, "/download") {
				s.handleInboundRelayDownload(ready.TransferID, ready.RelayPath, ready.RelayToken)
				continue
			}

			s.mu.Lock()
			item, ok := s.outbound[ready.TransferID]
			if ok {
				delete(s.outbound, ready.TransferID)
			}
			s.mu.Unlock()

			if ok {
				go func(it *PendingOutbound, tid, rPath, rTok string) {
					route, err := SendWithDirectFallback(
						it.FilePath,
						it.ByteSize,
						tid,
						it.DirectEndpoints,
						it.DirectToken,
						s.HubBaseURL,
						rPath,
						rTok,
					)
					if err != nil {
						NotifyDesktop("Send Failed", fmt.Sprintf("%s: %v", filepath.Base(it.FilePath), err))
					} else {
						NotifyDesktop("Sent via "+route, filepath.Base(it.FilePath))
					}
				}(item, ready.TransferID, ready.RelayPath, ready.RelayToken)
			}
		}
	}
}

func (s *DaemonSession) QueueFileSend(ctx context.Context, recipientID, filePath string) error {
	size, shaHex, err := HashFileSHA256(filePath)
	if err != nil {
		return err
	}
	tid := uuid.New().String()

	s.mu.Lock()
	conn := s.conn
	if conn == nil {
		s.mu.Unlock()
		return fmt.Errorf("not connected to hub")
	}
	s.outbound[tid] = &PendingOutbound{
		FilePath: filePath,
		ByteSize: size,
	}
	s.mu.Unlock()

	if err := s.sendMsg(ctx, conn, "transfer_offer", map[string]any{
		"transfer_id":  tid,
		"sender_id":    s.Keypair.DeviceID.String(),
		"recipient_id": recipientID,
		"file_name":    filepath.Base(filePath),
		"byte_size":    size,
		"sha256_hex":   shaHex,
	}); err != nil {
		s.mu.Lock()
		delete(s.outbound, tid)
		s.mu.Unlock()
		return err
	}
	return nil
}

func (s *DaemonSession) pingLoop(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.sendMsg(ctx, conn, "ping", nil)
		}
	}
}

func (s *DaemonSession) updateTrustedPeers(devices []PeerSummary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trustedPeers = make(map[string]bool, len(devices))
	ownID := s.Keypair.DeviceID.String()
	for _, d := range devices {
		if d.ID != ownID && d.TrustState == "trusted" {
			s.trustedPeers[d.ID] = true
		}
	}
}

func (s *DaemonSession) ForceReconnect() {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

func (s *DaemonSession) isTrustedPeer(deviceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trustedPeers[deviceID]
}

func (s *DaemonSession) handleInboundRelayDownload(transferID, relayPath, relayToken string) {
	s.mu.Lock()
	inItem, ok := s.inbound[transferID]
	if ok {
		delete(s.inbound, transferID)
	}
	s.mu.Unlock()

	if !ok {
		return
	}
	go func() {
		savedPath, err := DownloadFromHubRelay(
			s.HubBaseURL,
			relayPath,
			relayToken,
			transferID,
			inItem.FileName,
			inItem.ByteSize,
			inItem.SHA256Hex,
			inItem.DestDir,
		)
		if err != nil {
			NotifyDesktop("Receive Failed", fmt.Sprintf("%s: %v", inItem.FileName, err))
			return
		}
		s.notifyFileReady(inItem.FileName, savedPath)
		NotifyDesktopFile("File Received", fmt.Sprintf("%s saved to %s", inItem.FileName, inItem.DestDir), savedPath)
	}()
}

func (s *DaemonSession) sendMsg(ctx context.Context, conn *websocket.Conn, msgType string, data any) error {
	var env WireEnvelope
	env.Version.Major = 1
	env.Version.Minor = 0
	env.Payload.Type = msgType
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		env.Payload.Data = raw
	}
	return wsjson.Write(ctx, conn, env)
}

func (s *DaemonSession) BrowseRemoteDir(ctx context.Context, targetID, relPath string) (ListDirResponse, error) {
	reqID := uuid.New().String()
	ch := make(chan ListDirResponse, 1)

	s.mu.Lock()
	conn := s.conn
	if conn == nil {
		s.mu.Unlock()
		return ListDirResponse{}, fmt.Errorf("not connected to hub")
	}
	if s.pendingBrowse == nil {
		s.pendingBrowse = make(map[string]chan ListDirResponse)
	}
	s.pendingBrowse[reqID] = ch
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pendingBrowse, reqID)
		s.mu.Unlock()
	}()

	if err := s.sendMsg(ctx, conn, "list_dir_request", ListDirRequest{
		RequestID:      reqID,
		RequesterID:    s.Keypair.DeviceID.String(),
		TargetDeviceID: targetID,
		Path:           relPath,
	}); err != nil {
		return ListDirResponse{}, err
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-time.After(10 * time.Second):
		return ListDirResponse{}, fmt.Errorf("timed out waiting for peer directory listing")
	case <-ctx.Done():
		return ListDirResponse{}, ctx.Err()
	}
}

func (s *DaemonSession) RequestRemoteFile(ctx context.Context, targetID, relPath string) error {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return fmt.Errorf("not connected to hub")
	}
	return s.sendMsg(ctx, conn, "pull_file_request", PullFileRequest{
		RequesterID:    s.Keypair.DeviceID.String(),
		TargetDeviceID: targetID,
		Path:           relPath,
	})
}

func (s *DaemonSession) notifyFileReady(fileName, savedPath string) {
	s.mu.Lock()
	ch := s.fileWaiters[fileName]
	if ch != nil {
		delete(s.fileWaiters, fileName)
	}
	s.mu.Unlock()
	if ch != nil {
		ch <- savedPath
	}
}

func (s *DaemonSession) RequestRemoteFileAndWait(ctx context.Context, targetID, relPath string) (string, error) {
	baseName := filepath.Base(relPath)
	ch := make(chan string, 1)
	s.mu.Lock()
	if s.fileWaiters == nil {
		s.fileWaiters = make(map[string]chan string)

	}
	s.fileWaiters[baseName] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.fileWaiters, baseName)
		s.mu.Unlock()

	}()
	if err := s.RequestRemoteFile(ctx, targetID, relPath); err != nil {
		return "", err
	}
	select {
	case savedPath := <-ch:
		return savedPath, nil
	case <-time.After(60 * time.Second):
		return "", fmt.Errorf("timed out waiting for file %s", baseName)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
