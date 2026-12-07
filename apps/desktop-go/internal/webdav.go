package internal

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"path"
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

func StartWebDAVServer(ctx context.Context, addr string, session *DaemonSession) error {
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

	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.Background())
	}()

	err := srv.ListenAndServe()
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

func handleWebDAVGet(w http.ResponseWriter, r *http.Request, session *DaemonSession) {
	peerQuery, relPath := splitWebDAVPath(r.URL.Path)
	if peerQuery == "" || relPath == "" {
		http.Error(w, "cannot download directory", http.StatusBadRequest)
		return
	}

	peerID := ResolvePeerID(session.Profile, peerQuery)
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
