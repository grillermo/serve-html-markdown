package video

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Messages of ArticlesInboxError.
const (
	msgArticlesNotConfigured = "ARTICLES_INBOX_URL and ARTICLES_INBOX_SECRET must be configured."
	msgArticlesFailed        = "articles inbox delivery failed."
	msgArticlesUnreachable   = "articles inbox request could not be completed."
)

// ArticlesInboxError is a failed push to the articles inbox. Like RulinkyError,
// Message never holds the upstream body, the URL or the secret.
type ArticlesInboxError struct {
	Message string
	cause   error
}

func (e *ArticlesInboxError) Error() string { return e.Message }
func (e *ArticlesInboxError) Unwrap() error { return e.cause }

// ArticlesInbox pushes a finished summary, as an EPUB, to my-articles'
// POST /api/inbox (articles.chiq.me). It speaks readitsoon's webhook format: a
// JSON body with the file in base64, signed with
// X-ReadItSoon-Signature: v1=hex(HMAC-SHA256(secret, "<timestamp>.<body>")).
type ArticlesInbox struct {
	// HTTPClient defaults to newHTTPClient (no redirects).
	HTTPClient *http.Client
	// Now defaults to time.Now.
	Now func() time.Time

	endpoint string
	secret   string
}

// NewArticlesInbox returns a client for the inbox at endpoint (the full
// https://.../api/inbox URL) signing with secret, my-articles'
// READITSOON_WEBHOOK_SECRET.
func NewArticlesInbox(endpoint, secret string) (*ArticlesInbox, error) {
	endpoint, secret = strings.TrimSpace(endpoint), strings.TrimSpace(secret)
	if endpoint == "" || secret == "" {
		return nil, &ArticlesInboxError{Message: msgArticlesNotConfigured}
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, &ArticlesInboxError{Message: "ARTICLES_INBOX_URL must be an http(s) URL."}
	}
	return &ArticlesInbox{endpoint: endpoint, secret: secret}, nil
}

// Article is one summary to deliver.
type Article struct {
	// EventID makes a redelivery a duplicate in the inbox (it dedupes on it).
	EventID   string
	Title     string
	Author    string
	SourceURL string
	HTML      string
	SentAt    time.Time
}

// Push builds the EPUB and posts it. A 2xx (201 created, 200 duplicate) is
// success; anything else is an *ArticlesInboxError.
func (c *ArticlesInbox) Push(ctx context.Context, a Article) error {
	epub, err := BuildEPUB(a.Title, a.Author, a.SourceURL, a.HTML, a.SentAt)
	if err != nil {
		return &ArticlesInboxError{Message: msgArticlesFailed, cause: err}
	}
	body, err := json.Marshal(map[string]any{
		"event_id": a.EventID,
		"event":    "article.sent",
		"title":    a.Title,
		"author":   a.Author,
		"url":      a.SourceURL,
		"sent_at":  a.SentAt.UTC().Format(time.RFC3339),
		"file": map[string]string{
			"name":         slugName(a.Title) + ".epub",
			"content_type": "application/epub+zip",
			"data":         base64.StdEncoding.EncodeToString(epub),
		},
	})
	if err != nil {
		return &ArticlesInboxError{Message: msgArticlesFailed, cause: err}
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	timestamp := strconv.FormatInt(now().Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return &ArticlesInboxError{Message: msgArticlesFailed, cause: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "serve-html-markdown/1")
	req.Header.Set("X-ReadItSoon-Event-Id", a.EventID)
	req.Header.Set("X-ReadItSoon-Timestamp", timestamp)
	req.Header.Set("X-ReadItSoon-Signature", SignInbox(c.secret, timestamp, body))

	client := c.HTTPClient
	if client == nil {
		client = newHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return &ArticlesInboxError{Message: msgArticlesUnreachable, cause: errors.Join(ctxErr, err)}
		}
		return &ArticlesInboxError{Message: msgArticlesUnreachable, cause: err}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &ArticlesInboxError{Message: fmt.Sprintf("%s (HTTP %d)", msgArticlesFailed, resp.StatusCode)}
	}
	return nil
}

// SignInbox is readitsoon's webhook signature.
func SignInbox(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

func slugName(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 80 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "video-summary"
	}
	return s
}

// BuildEPUB makes a one-chapter EPUB 3 of the summary. The summary HTML (an
// LLM's, not necessarily well-formed) is parsed and re-serialized so the
// chapter is XHTML.
func BuildEPUB(title, author, sourceURL, summaryHTML string, modified time.Time) ([]byte, error) {
	if strings.TrimSpace(title) == "" {
		title = "Video summary"
	}
	body, err := xhtmlFragment(summaryHTML)
	if err != nil {
		return nil, err
	}
	esc := html.EscapeString
	var source string
	if sourceURL != "" {
		source = fmt.Sprintf(`<p><a href="%s">%s</a></p>`, esc(sourceURL), esc(sourceURL))
	}
	chapter := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="en">
<head><meta charset="UTF-8"/><title>` + esc(title) + `</title></head>
<body>
<h1>` + esc(title) + `</h1>
` + source + `
` + body + `
</body>
</html>
`
	nav := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="en">
<head><meta charset="UTF-8"/><title>` + esc(title) + `</title></head>
<body><nav epub:type="toc" id="toc"><ol><li><a href="index.xhtml">` + esc(title) + `</a></li></ol></nav></body>
</html>
`
	id := "urn:serve-html-markdown:" + slugName(title) + ":" + strconv.FormatInt(modified.Unix(), 10)
	var sourceMeta string
	if sourceURL != "" {
		sourceMeta = "\n    <dc:source>" + esc(sourceURL) + "</dc:source>"
	}
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:identifier id="bookid">` + esc(id) + `</dc:identifier>
    <dc:title>` + esc(title) + `</dc:title>
    <dc:creator>` + esc(author) + `</dc:creator>
    <dc:language>en</dc:language>` + sourceMeta + `
    <meta property="dcterms:modified">` + modified.UTC().Format("2006-01-02T15:04:05Z") + `</meta>
  </metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="chapter" href="index.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine><itemref idref="chapter"/></spine>
</package>
`
	container := `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>
`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// The mimetype entry comes first and uncompressed (EPUB OCF).
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, "application/epub+zip"); err != nil {
		return nil, err
	}
	for _, f := range []struct{ name, data string }{
		{"META-INF/container.xml", container},
		{"OEBPS/content.opf", opf},
		{"OEBPS/nav.xhtml", nav},
		{"OEBPS/index.xhtml", chapter},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// xhtmlFragment parses summaryHTML as the content of a <body> and serializes
// it back: tags closed, void elements self-closed, attributes quoted, named
// entities turned into characters. Scripts and styles are dropped.
func xhtmlFragment(summaryHTML string) (string, error) {
	ctxNode := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(summaryHTML), ctxNode)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, n := range nodes {
		dropUnsafe(n)
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			continue
		}
		if err := html.Render(&b, n); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

func dropUnsafe(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && (c.Data == "script" || c.Data == "style") {
			n.RemoveChild(c)
		} else {
			dropUnsafe(c)
		}
		c = next
	}
}
