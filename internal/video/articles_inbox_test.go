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
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// verify is my-articles' inbox check (internal/inbox.ValidSignature), written
// out again so the client is tested against the receiver, not against itself.
func verify(secret, timestamp string, body []byte, signature string) bool {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return hmac.Equal([]byte("v1="+hex.EncodeToString(m.Sum(nil))), []byte(signature))
}

func TestArticlesInboxPushesASignedEPUB(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/api/inbox" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if ts := r.Header.Get("X-ReadItSoon-Timestamp"); ts != "1800000000" ||
			!verify("whsec_x", ts, body, r.Header.Get("X-ReadItSoon-Signature")) {
			t.Errorf("bad signature: %v", r.Header)
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()

	c, err := NewArticlesInbox(srv.URL+"/api/inbox", "whsec_x")
	if err != nil {
		t.Fatal(err)
	}
	c.Now = func() time.Time { return now }
	err = c.Push(context.Background(), Article{
		EventID: "video_7", Title: "The Idea & More", Author: "YouTube",
		SourceURL: "https://www.youtube.com/watch?v=abc", SentAt: now,
		HTML: `<h2>Point</h2><p>one<br>two &nbsp; <b>bold</p><script>alert(1)</script><img src="x.png">`,
	})
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"event_id": "video_7", "event": "article.sent", "title": "The Idea & More", "author": "YouTube",
		"url": "https://www.youtube.com/watch?v=abc", "sent_at": "2027-01-15T08:00:00Z",
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %q", k, got[k], want)
		}
	}
	file := got["file"].(map[string]any)
	if file["content_type"] != "application/epub+zip" || file["name"] != "the-idea-more.epub" {
		t.Errorf("file %v", file["name"])
	}
	data, err := base64.StdEncoding.DecodeString(file["data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		t.Fatal("not a zip")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Fatalf("first entry %q method %d", zr.File[0].Name, zr.File[0].Method)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if files["mimetype"] != "application/epub+zip" {
		t.Errorf("mimetype %q", files["mimetype"])
	}
	for _, name := range []string{"META-INF/container.xml", "OEBPS/content.opf", "OEBPS/nav.xhtml", "OEBPS/index.xhtml"} {
		d := xml.NewDecoder(strings.NewReader(files[name]))
		d.Strict = true
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s is not well-formed XML: %v\n%s", name, err, files[name])
			}
		}
	}
	chapter := files["OEBPS/index.xhtml"]
	if strings.Contains(chapter, "script") || !strings.Contains(chapter, "<br/>") || !strings.Contains(chapter, "<h2>Point</h2>") ||
		!strings.Contains(chapter, "The Idea &amp; More") {
		t.Errorf("chapter:\n%s", chapter)
	}
}

func TestArticlesInboxNon2xxIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	c, _ := NewArticlesInbox(srv.URL, "s")
	err := c.Push(context.Background(), Article{EventID: "video_1", Title: "t", HTML: "<p>x</p>", SentAt: time.Now()})
	if err == nil || err.Error() != "articles inbox delivery failed. (HTTP 401)" {
		t.Fatalf("err %v", err)
	}
}

func TestNewArticlesInboxNeedsURLAndSecret(t *testing.T) {
	for _, tc := range [][2]string{{"", "s"}, {"https://a.test/api/inbox", ""}, {"ftp://a.test", "s"}} {
		if _, err := NewArticlesInbox(tc[0], tc[1]); err == nil {
			t.Errorf("%q %q: no error", tc[0], tc[1])
		}
	}
}
