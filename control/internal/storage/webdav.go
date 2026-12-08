// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// WebDAVClient implements RemoteBackend over standard RFC 4918 HTTP/HTTPS WebDAV
// using 100% pure Go stdlib (`net/http` + `encoding/xml`).
type WebDAVClient struct {
	baseURL    *url.URL
	username   string
	password   string
	httpClient *http.Client
}

func NewWebDAVClient(cfg RemoteConfig) (*WebDAVClient, error) {
	rawURL := strings.TrimSpace(cfg.EndpointOrHost)
	if rawURL == "" {
		return nil, fmt.Errorf("webdav: endpoint URL is required")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("webdav: invalid http(s) URL %q", rawURL)
	}
	if cfg.RemoteBasePath != "" {
		parsed.Path = path.Join(parsed.Path, cfg.RemoteBasePath)
	}
	if !strings.HasSuffix(parsed.Path, "/") {
		parsed.Path += "/"
	}
	return &WebDAVClient{
		baseURL:  parsed,
		username: cfg.Username,
		password: cfg.Password,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}, nil
}

func (w *WebDAVClient) VerifyConnection(ctx context.Context) error {
	_, err := w.propfindDepth1(ctx, "")
	return err
}

// ListFiles walks the remote WebDAV collection hierarchy recursively via Depth-1 PROPFIND.
func (w *WebDAVClient) ListFiles(ctx context.Context) ([]RemoteObject, error) {
	var out []RemoteObject
	visited := make(map[string]bool)
	queue := []string{""}

	for len(queue) > 0 {
		relDir := queue[0]
		queue = queue[1:]
		if visited[relDir] {
			continue
		}
		visited[relDir] = true

		entries, err := w.propfindDepth1(ctx, relDir)
		if err != nil {
			return nil, err
		}
		for _, ent := range entries {
			if ent.relPath == "" || strings.Trim(ent.relPath, "/") == strings.Trim(relDir, "/") {
				continue
			}
			if ent.isDir {
				queue = append(queue, strings.Trim(ent.relPath, "/"))
			} else {
				out = append(out, RemoteObject{
					RelativePath: strings.TrimLeft(ent.relPath, "/"),
					SizeBytes:    ent.sizeBytes,
					ModTime:      ent.modTime,
				})
			}
		}
	}
	return out, nil
}

func (w *WebDAVClient) Download(ctx context.Context, remoteRelPath string, dst io.Writer) (int64, error) {
	target := w.resolveRelURL(remoteRelPath, false)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	w.applyAuth(req)

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("webdav GET %s: HTTP %d", remoteRelPath, resp.StatusCode)
	}
	return io.Copy(dst, resp.Body)
}

func (w *WebDAVClient) Upload(ctx context.Context, remoteRelPath string, src io.Reader) error {
	clean := strings.Trim(strings.ReplaceAll(remoteRelPath, "\\", "/"), "/")
	if dir := path.Dir(clean); dir != "." && dir != "/" {
		_ = w.ensureRemoteDirs(ctx, dir)
	}
	target := w.resolveRelURL(clean, false)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, src)
	if err != nil {
		return err
	}
	w.applyAuth(req)

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webdav PUT %s: HTTP %d", clean, resp.StatusCode)
	}
	return nil
}

func (w *WebDAVClient) ensureRemoteDirs(ctx context.Context, relDir string) error {
	parts := strings.Split(strings.Trim(relDir, "/"), "/")
	cur := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		req, err := http.NewRequestWithContext(ctx, "MKCOL", w.resolveRelURL(cur, true), nil)
		if err != nil {
			return err
		}
		w.applyAuth(req)
		resp, err := w.httpClient.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
	}
	return nil
}

type davEntry struct {
	relPath   string
	isDir     bool
	sizeBytes int64
	modTime   time.Time
}

type davMultistatus struct {
	Responses []struct {
		Href     string `xml:"href"`
		Propstat []struct {
			Prop struct {
				ResourceType struct {
					Collection *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
				ContentLength string `xml:"getcontentlength"`
				LastModified  string `xml:"getlastmodified"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

func (w *WebDAVClient) propfindDepth1(ctx context.Context, relDir string) ([]davEntry, error) {
	body := `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/></D:prop></D:propfind>`
	target := w.resolveRelURL(relDir, true)
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", target, bytes.NewBufferString(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	w.applyAuth(req)

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("webdav PROPFIND %s: HTTP %d", relDir, resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, fmt.Errorf("webdav parse multistatus XML: %w", err)
	}

	basePath := w.baseURL.Path
	var out []davEntry
	for _, r := range ms.Responses {
		hrefPath := r.Href
		if u, err := url.Parse(r.Href); err == nil && u.Path != "" {
			hrefPath = u.Path
		}
		decodedHref, err := url.PathUnescape(hrefPath)
		if err == nil {
			hrefPath = decodedHref
		}
		if !strings.HasPrefix(hrefPath, basePath) {
			// Handle missing trailing slash on root collection href
			if hrefPath+"/" == basePath {
				continue
			}
			continue
		}
		rel := strings.Trim(strings.TrimPrefix(hrefPath, basePath), "/")
		isDir := strings.HasSuffix(hrefPath, "/")
		var size int64
		var mtime time.Time
		for _, ps := range r.Propstat {
			if ps.Prop.ResourceType.Collection != nil {
				isDir = true
			}
			if ps.Prop.ContentLength != "" {
				size, _ = strconv.ParseInt(strings.TrimSpace(ps.Prop.ContentLength), 10, 64)
			}
			if ps.Prop.LastModified != "" {
				if t, err := http.ParseTime(strings.TrimSpace(ps.Prop.LastModified)); err == nil {
					mtime = t
				}
			}
		}
		out = append(out, davEntry{
			relPath:   rel,
			isDir:     isDir,
			sizeBytes: size,
			modTime:   mtime,
		})
	}
	return out, nil
}

func (w *WebDAVClient) resolveRelURL(rel string, isDir bool) string {
	u := *w.baseURL
	clean := strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if clean != "" {
		var escapedParts []string
		for _, seg := range strings.Split(clean, "/") {
			escapedParts = append(escapedParts, url.PathEscape(seg))
		}
		u.RawPath = strings.TrimRight(w.baseURL.Path, "/") + "/" + strings.Join(escapedParts, "/")
		u.Path = strings.TrimRight(w.baseURL.Path, "/") + "/" + clean
		if isDir {
			u.RawPath += "/"
			u.Path += "/"
		}
	}
	return u.String()
}

func (w *WebDAVClient) applyAuth(req *http.Request) {
	if w.username != "" || w.password != "" {
		req.SetBasicAuth(w.username, w.password)
	}
}
