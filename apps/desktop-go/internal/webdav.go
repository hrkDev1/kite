package internal

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

type davProp struct {
	DisplayName  string
	IsDir        bool
	ByteSize     int64
	ModifiedUnix int64
	Href         string
}

// ListenWebDAV binds the preferred address (e.g. 127.0.0.1:47825) or falls back
// to an available local port if another user or profile already holds it.
func ListenWebDAV(preferredAddr string) (net.Listener, string, error) {
	if ln, err := net.Listen("tcp", preferredAddr); err == nil {
		return ln, "webdav://" + ln.Addr().String() + "/", nil
	}

	host, portStr, splitErr := net.SplitHostPort(preferredAddr)
	if splitErr != nil {
		host = "127.0.0.1"
	}
	if basePort, convErr := strconv.Atoi(portStr); convErr == nil {
		for offset := 1; offset <= 20; offset++ {
			addr := net.JoinHostPort(host, strconv.Itoa(basePort+offset))
			if ln, err := net.Listen("tcp", addr); err == nil {
				return ln, "webdav://" + ln.Addr().String() + "/", nil
			}
		}
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return nil, "", err
	}
	return ln, "webdav://" + ln.Addr().String() + "/", nil
}

func StartWebDAVServer(ctx context.Context, addr string, session *DaemonSession) error {
	ln, _, err := ListenWebDAV(addr)
	if err != nil {
		return err
	}
	return ServeWebDAV(ctx, ln, session)
}

func ServeWebDAV(ctx context.Context, ln net.Listener, session *DaemonSession) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "OPTIONS":
			w.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
			w.Header().Set("DAV", "1")
			w.WriteHeader(http.StatusOK)

		case "PROPFIND":
			handleWebDAVPropfind(w, r, session)

		case "GET", "HEAD":
			handleWebDAVGet(w, r, session)

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	srv := &http.Server{Handler: mux}
	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.Background())
	}()

	err := srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func splitWebDAVPath(urlPath string) (peerQuery string, relPath string) {
	cleaned := strings.Trim(path.Clean("/"+urlPath), "/")
	if cleaned == "" {
		return "", ""
	}
	parts := strings.SplitN(cleaned, "/", 2)
	peerQuery = parts[0]
	if len(parts) == 2 {
		relPath = parts[1]
	}
	return peerQuery, relPath
}

func handleWebDAVPropfind(w http.ResponseWriter, r *http.Request, session *DaemonSession) {
	depth := r.Header.Get("Depth")
	if depth == "" {
		depth = "1"
	}

	peerQuery, relPath := splitWebDAVPath(r.URL.Path)
	var items []davProp

	// Root "/" lists all cached/online trusted peers as folders
	if peerQuery == "" {
		items = append(items, davProp{Href: "/", DisplayName: "Kite", IsDir: true, ModifiedUnix: time.Now().Unix()})
		if depth != "0" {
			for _, p := range LoadCachedPeers(session.Profile) {
				items = append(items, davProp{
					Href:         "/" + url.PathEscape(p.DisplayName) + "/",
					DisplayName:  p.DisplayName,
					IsDir:        true,
					ModifiedUnix: time.Now().Unix(),
				})
			}
		}
		writeMultiStatus(w, items)
		return
	}

	peerID := ResolvePeerID(session.Profile, peerQuery)
	resp, err := session.BrowseRemoteDir(r.Context(), peerID, relPath)
	if err != nil || resp.Error != "" {
		if relPath != "" {
			if fileEntry, ok := lookupRemoteFileEntry(r.Context(), session, peerID, relPath); ok {
				fileHref := "/" + url.PathEscape(peerQuery)
				for _, seg := range strings.Split(relPath, "/") {
					fileHref += "/" + url.PathEscape(seg)
				}
				writeMultiStatus(w, []davProp{{
					Href:         fileHref,
					DisplayName:  fileEntry.Name,
					IsDir:        false,
					ByteSize:     fileEntry.ByteSize,
					ModifiedUnix: fileEntry.ModifiedUnix,
				}})
				return
			}
		}
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	baseHref := "/" + url.PathEscape(peerQuery) + "/"
	if relPath != "" {
		for _, seg := range strings.Split(relPath, "/") {
			baseHref += url.PathEscape(seg) + "/"
		}
	}

	selfName := peerQuery
	if relPath != "" {
		selfName = path.Base(relPath)
	}
	items = append(items, davProp{
		Href:         baseHref,
		DisplayName:  selfName,
		IsDir:        true,
		ModifiedUnix: time.Now().Unix(),
	})

	if depth != "0" {
		for _, e := range resp.Entries {
			href := baseHref + url.PathEscape(e.Name)
			if e.IsDir {
				href += "/"
			}
			items = append(items, davProp{
				Href:         href,
				DisplayName:  e.Name,
				IsDir:        e.IsDir,
				ByteSize:     e.ByteSize,
				ModifiedUnix: e.ModifiedUnix,
			})
		}
	}

	writeMultiStatus(w, items)
}

func lookupRemoteFileEntry(ctx context.Context, session *DaemonSession, peerID, relPath string) (DirEntry, bool) {
	parentDir := path.Dir(relPath)
	if parentDir == "." {
		parentDir = ""
	}
	resp, err := session.BrowseRemoteDir(ctx, peerID, parentDir)
	if err != nil || resp.Error != "" {
		return DirEntry{}, false
	}
	base := path.Base(relPath)
	for _, e := range resp.Entries {
		if e.Name == base && !e.IsDir {
			return e, true
		}
	}
	return DirEntry{}, false
}

func handleWebDAVGet(w http.ResponseWriter, r *http.Request, session *DaemonSession) {
	peerQuery, relPath := splitWebDAVPath(r.URL.Path)
	if peerQuery == "" || relPath == "" {
		http.Error(w, "cannot download directory", http.StatusBadRequest)
		return
	}

	peerID := ResolvePeerID(session.Profile, peerQuery)
	if r.Method == http.MethodHead {
		if entry, ok := lookupRemoteFileEntry(r.Context(), session, peerID, relPath); ok {
			w.Header().Set("Content-Length", strconv.FormatInt(entry.ByteSize, 10))
			if entry.ModifiedUnix > 0 {
				w.Header().Set("Last-Modified", time.Unix(entry.ModifiedUnix, 0).UTC().Format(http.TimeFormat))
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	localPath, err := session.RequestRemoteFileAndWait(r.Context(), peerID, relPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	http.ServeFile(w, r, localPath)
}

func writeMultiStatus(w http.ResponseWriter, items []davProp) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<D:multistatus xmlns:D="DAV:">`)
	for _, it := range items {
		b.WriteString("<D:response>")
		fmt.Fprintf(&b, "<D:href>%s</D:href>", xmlEscape(it.Href))
		b.WriteString("<D:propstat><D:prop>")
		fmt.Fprintf(&b, "<D:displayname>%s</D:displayname>", xmlEscape(it.DisplayName))
		if it.IsDir {
			b.WriteString("<D:resourcetype><D:collection/></D:resourcetype>")
		} else {
			b.WriteString("<D:resourcetype/>")
			fmt.Fprintf(&b, "<D:getcontentlength>%d</D:getcontentlength>", it.ByteSize)
		}
		if it.ModifiedUnix > 0 {
			mod := time.Unix(it.ModifiedUnix, 0).UTC().Format(http.TimeFormat)
			fmt.Fprintf(&b, "<D:getlastmodified>%s</D:getlastmodified>", mod)
		}
		b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>")
		b.WriteString("</D:response>")
	}
	b.WriteString("</D:multistatus>")

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write([]byte(b.String()))
}

func xmlEscape(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
