package internal

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type DirEntry struct {
	Name         string `json:"name"`
	IsDir        bool   `json:"is_dir"`
	ByteSize     int64  `json:"byte_size"`
	ModifiedUnix int64  `json:"modified_unix"`
}

type ListDirRequest struct {
	RequestID      string `json:"request_id"`
	RequesterID    string `json:"requester_id"`
	TargetDeviceID string `json:"target_device_id"`
	Path           string `json:"path"`
}

type ListDirResponse struct {
	RequestID      string     `json:"request_id"`
	RequesterID    string     `json:"requester_id"`
	TargetDeviceID string     `json:"target_device_id"`
	Path           string     `json:"path"`
	Entries        []DirEntry `json:"entries"`
	Error          string     `json:"error,omitempty"`
}

type PullFileRequest struct {
	RequesterID    string `json:"requester_id"`
	TargetDeviceID string `json:"target_device_id"`
	Path           string `json:"path"`
}

var blockedTopLevel = map[string]bool{
	".ssh":         true,
	".gnupg":       true,
	".aws":         true,
	".kube":        true,
	".config":      true,
	".local":       true,
	".pki":         true,
	".mozilla":     true,
	".thunderbird": true,
}

func BrowseRoot(profile string) string {
	if cfgPath, err := DefaultConfigPath(profile); err == nil {
		if cfg, err := LoadClientConfig(cfgPath); err == nil && strings.TrimSpace(cfg.BrowseRoot) != "" {
			return strings.TrimSpace(cfg.BrowseRoot)
		}
	}
	home, _ := os.UserHomeDir()
	return home
}

func BrowseDisabled(profile string) bool {
	if cfgPath, err := DefaultConfigPath(profile); err == nil {
		if cfg, err := LoadClientConfig(cfgPath); err == nil {
			return cfg.DisableBrowse
		}
	}
	return false
}

func ResolveSafePath(rootDir, relPath string) (cleanRel string, absTarget string, err error) {
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", "", fmt.Errorf("invalid browse root: %w", err)
	}

	cleaned := filepath.Clean(strings.TrimLeft(filepath.FromSlash(relPath), string(filepath.Separator)))
	if cleaned == "." {
		cleaned = ""
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("access denied")
	}

	candidate := filepath.Join(realRoot, cleaned)
	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", err
	}

	relCheck, err := filepath.Rel(realRoot, realTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("access denied")
	}
	if relCheck == "." {
		relCheck = ""
	}

	if isSensitiveRelPath(relCheck) {
		return "", "", fmt.Errorf("access denied")
	}

	return filepath.ToSlash(relCheck), realTarget, nil
}

func ListSharedDirectory(rootDir, relPath string) (string, []DirEntry, error) {
	cleanRel, absDir, err := ResolveSafePath(rootDir, relPath)
	if err != nil {
		return "", nil, err
	}

	items, err := os.ReadDir(absDir)
	if err != nil {
		return "", nil, err
	}

	entries := make([]DirEntry, 0, len(items))
	for _, item := range items {
		name := item.Name()
		subRel := name
		if cleanRel != "" {
			subRel = cleanRel + "/" + name
		}
		if isSensitiveRelPath(subRel) {
			continue
		}

		info, err := item.Info()
		if err != nil {
			continue
		}
		var size int64
		if !info.IsDir() {
			size = info.Size()
		}
		entries = append(entries, DirEntry{
			Name:         name,
			IsDir:        info.IsDir(),
			ByteSize:     size,
			ModifiedUnix: info.ModTime().Unix(),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	return cleanRel, entries, nil
}

func isSensitiveRelPath(slashRel string) bool {
	if slashRel == "" {
		return false
	}
	parts := strings.Split(slashRel, "/")
	if blockedTopLevel[parts[0]] {
		return true
	}
	for _, part := range parts {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}
