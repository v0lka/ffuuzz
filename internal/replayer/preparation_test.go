package replayer

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Freeze the previous substitution behavior as an independent reference.
func referenceSubstitution(s string, variables map[string]string) (string, error) {
	var out strings.Builder
	appendPart := func(v string) error {
		if len(v) > maxRequestBody-out.Len() {
			return fmt.Errorf("expanded request field exceeds %d bytes", maxRequestBody)
		}
		out.WriteString(v)
		return nil
	}
	for {
		start := strings.Index(s, "{{")
		if start < 0 {
			if err := appendPart(s); err != nil {
				return "", err
			}
			break
		}
		end := strings.Index(s[start+2:], "}}")
		if end < 0 {
			if err := appendPart(s); err != nil {
				return "", err
			}
			break
		}
		end += start + 2
		if err := appendPart(s[:start]); err != nil {
			return "", err
		}
		value, ok := variables[s[start+2:end]]
		if !ok {
			value = s[start : end+2]
		}
		if err := appendPart(value); err != nil {
			return "", err
		}
		s = s[end+2:]
	}
	return out.String(), nil
}

func referencePreparation(ex *model.Exchange, variables map[string]string) error {
	var err error
	if ex.Request.Path, err = referenceSubstitution(ex.Request.Path, variables); err != nil {
		return err
	}
	if ex.Request.Query, err = referenceSubstitution(ex.Request.Query, variables); err != nil {
		return err
	}
	body, err := decodeRequestBody(ex.Request, maxRequestBody)
	if err != nil {
		return err
	}
	substituted, err := referenceSubstitution(string(body), variables)
	if err != nil {
		return err
	}
	ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(substituted))
	for key, values := range ex.Request.Headers {
		for i, value := range values {
			if values[i], err = referenceSubstitution(value, variables); err != nil {
				return err
			}
		}
		ex.Request.Headers[key] = values
	}
	return nil
}

// Compare bytes, errors and partial snapshots, not just a successful status.
func checkPreparedRequest(t *testing.T, ex model.Exchange, variables map[string]string) {
	t.Helper()
	want, got := model.CloneExchange(ex), model.CloneExchange(ex)
	wantErr := referencePreparation(&want, variables)
	wc := &WorkerContext{Variables: variables}
	body, gotErr := wc.prepareRequest(&got, replayRequestLimits(model.HTTPRequestLimits{}))
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
		t.Fatalf("preparation changed: errors=%v/%v, equal=%t", gotErr, wantErr, reflect.DeepEqual(got, want))
	}
	if gotErr == nil {
		wantBody, err := base64.StdEncoding.DecodeString(want.Request.BodyB64)
		if err != nil || !bytes.Equal(body, wantBody) {
			t.Fatal("prepared wire body differs from the snapshot")
		}
	}
}

func TestPreparedRequestEquivalence(t *testing.T) {
	for _, encoded := range []string{"", "Zg==", "Zh==", "Zm8=", "Zm9=", "Zm9v", "\r\nZg==\n", "!", "eA=", strings.Repeat("A", base64.StdEncoding.EncodedLen(maxRequestBody)+1)} {
		checkPreparedRequest(t, model.Exchange{Request: model.RequestData{Path: "/{{id}}", BodyB64: encoded}}, map[string]string{"id": "42"})
	}
	for _, variables := range []map[string]string{nil, {}, {"id": "42", "token": "{{id}}"}, {"id": "", "token": "\x00\xff"}} {
		for _, body := range []string{"\x00\xff\x80plain", "{{token}}|{{id}}|{{unknown}}", "{{unfinished", strings.Repeat("x", maxRequestBody)} {
			ex := model.Exchange{Request: model.RequestData{Path: "/{{id}}", Query: "q={{token}}", Headers: http.Header{"X-Probe": {"{{token}}", "plain"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}
			checkPreparedRequest(t, ex, variables)
		}
	}
	// Bounds remain enforced for fields and decoded bodies, with and without vars.
	large := strings.Repeat("x", maxRequestBody+1)
	for _, request := range []model.RequestData{{Path: large}, {Query: large}, {Headers: http.Header{"X-Probe": {large}}}, {BodyB64: "eA==", BodyTruncated: true}, {BodyB64: base64.StdEncoding.EncodeToString([]byte("{{huge}}"))}} {
		checkPreparedRequest(t, model.Exchange{Request: request}, nil)
		checkPreparedRequest(t, model.Exchange{Request: request}, map[string]string{"huge": large})
	}
	// Large placeholder names may shrink; do not reject by input size alone.
	checkPreparedRequest(t, model.Exchange{Request: model.RequestData{Path: "{{" + large + "}}"}}, map[string]string{large: "short"})
}

// Race-check independent workers sharing a corpus and retaining previous bodies.
func TestReplayPreparationRetainsOwnedBodies(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/{{id}}", Headers: http.Header{"X-Probe": {"{{id}}"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("\x00\xff{{id}}"))}}
	original := model.CloneExchange(ex)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wc := NewWorkerContext(0, zerolog.Nop())
			var retained []*http.Request
			wc.Client.Transport = completedTransport(func(req *http.Request) (*http.Response, error) {
				retained = append(retained, req)
				_, err := io.Copy(io.Discard, req.Body)
				if err != nil {
					return nil, err
				}
				_ = req.Body.Close()
				return &http.Response{StatusCode: 204, Body: http.NoBody, Header: make(http.Header), Request: req}, nil
			})
			rep := New(nil, zerolog.Nop())
			for i := 0; i < 32; i++ {
				wc.Variables["id"] = fmt.Sprint(i)
				result := rep.ReplayExchange(context.Background(), ex, "http://example.test", wc)
				if result.Err != nil || result.Exchange.Request.Headers["X-Probe"][0] != fmt.Sprint(i) {
					t.Error("incorrect worker substitution")
					return
				}
				// Retained GetBody closures must survive all later replay preparations.
				for j, request := range retained {
					reader, err := request.GetBody()
					if err != nil {
						t.Error(err)
						return
					}
					body, err := io.ReadAll(reader)
					_ = reader.Close()
					if err != nil || string(body) != "\x00\xff"+fmt.Sprint(j) {
						t.Error("a later replay changed an earlier body")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if !reflect.DeepEqual(ex, original) {
		t.Fatal("shared corpus was modified")
	}
}

func FuzzPreparedRequestEquivalence(f *testing.F) {
	f.Add("\x00\xff{{token}}|{{unknown}}", "/{{token}}", "q={{token}}", "{{token}}", "{{unknown}}")
	f.Add("plain", "/plain", "", "plain", "")
	f.Fuzz(func(t *testing.T, body, path, query, header, value string) {
		// Bound the reference's allocations independently of replay's large limit.
		if len(body)+len(path)+len(query)+len(header)+len(value) > 8192 {
			t.Skip()
		}
		ex := model.Exchange{Request: model.RequestData{Path: path, Query: query, BodyB64: base64.StdEncoding.EncodeToString([]byte(body)), Headers: http.Header{"X-Probe": {header}}}}
		checkPreparedRequest(t, ex, map[string]string{"token": value})
	})
}
