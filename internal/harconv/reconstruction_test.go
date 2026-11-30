package harconv

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"ffuuzz/internal/curlexport"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// A complete form remains usable when reconstruction changes its encoded length.
func TestHARReconstructedFormsRemainCompleteAndReplayable(t *testing.T) {
	for _, boundarySize := range []int{1, 70, 0} {
		t.Run(fmt.Sprint(boundarySize), func(t *testing.T) {
			original := []byte("%74ag=one")
			contentType := "application/x-www-form-urlencoded"
			if boundarySize > 0 {
				var buffer bytes.Buffer
				writer := multipart.NewWriter(&buffer)
				if err := writer.SetBoundary(strings.Repeat("b", boundarySize)); err != nil {
					t.Fatal(err)
				}
				if err := writer.WriteField("tag", "one"); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				original, contentType = buffer.Bytes(), writer.FormDataContentType()
			}

			// Compare the received wire body and declared size with the reconstructed bytes.
			type received struct {
				body   []byte
				length int64
				err    error
			}
			observed := make(chan received, 1)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				observed <- received{body, r.ContentLength, err}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer target.Close()
			request := map[string]any{
				"method": "POST", "url": target.URL + "/upload", "bodySize": len(original),
				"headers": []map[string]string{
					{"name": "Content-Type", "value": contentType},
					{"name": "content-length", "value": strconv.Itoa(len(original))},
				},
				"postData": map[string]any{"mimeType": contentType, "params": []map[string]string{{"name": "tag", "value": "one"}}},
			}
			data, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			rows, _, err := Parse(harDocument(string(data), `{"status":200}`), Options{})
			if err != nil {
				t.Fatal(err)
			}
			ex := rows[0].Entries[0]
			body, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
			if err != nil || ex.Request.BodyTruncated || firstHeader(ex.Request.Headers, "Content-Length") != strconv.Itoa(len(body)) {
				t.Fatal("reconstructed body kept captured framing", ex.Request, err)
			}
			if _, err := curlexport.Render(target.URL, ex); err != nil {
				t.Fatal(err)
			}
			result := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, target.URL, nil)
			if result.Err != nil || result.StatusCode != http.StatusNoContent {
				t.Fatal(result.Err, result.StatusCode)
			}
			got := <-observed
			if got.err != nil || !bytes.Equal(got.body, body) || got.length != int64(len(body)) {
				t.Fatal(got)
			}
		})
	}
}

// Raw or omitted body bytes still use the captured length to detect missing data.
func TestHARCapturedBodyTruncationIsNotReclassified(t *testing.T) {
	for _, post := range []string{"", `,"postData":{"mimeType":"text/plain","text":"short"}`} {
		request := `{"method":"POST","url":"https://example.test/a","bodySize":100` + post + `}`
		rows, _, err := Parse(harDocument(request, `{"status":200}`), Options{})
		if err != nil || !rows[0].Entries[0].Request.BodyTruncated {
			t.Fatal(rows, err)
		}
	}
}

func TestHARPreservesExplicitEmptyQuery(t *testing.T) {
	rows, _, err := Parse(harDocument(`{"method":"GET","url":"https://example.test/action?"}`, `{"status":200}`), Options{})
	if err != nil || !rows[0].Entries[0].Request.ForceQuery || rows[0].Entries[0].Request.Query != "" {
		t.Fatal(rows, err)
	}
}
