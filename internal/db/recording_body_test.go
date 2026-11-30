package db

import (
	"bytes"
	"encoding/base64"
	"github.com/rs/zerolog"
	"testing"
)

// Every positive byte limit must be respected by both request and response bodies.
func TestRecordingBodyLimitCountsDecodedBytes(t *testing.T) {
	body := bytes.Repeat([]byte{0, 1, 2, 255}, 384)
	encoded := base64.StdEncoding.EncodeToString(body)
	for _, limit := range []int{0, 1, 2, 3, 4, 5, 1024, 1535, 1536, 2048} {
		row := exchangeRow{ReqBodyB64: encoded, RespBodyB64: encoded}
		ex := row.toModel(limit, zerolog.Nop())
		want := len(body)
		if limit > 0 && limit < want {
			want = limit
		}
		for _, got := range []string{ex.Request.BodyB64, ex.Response.BodyB64} {
			decoded, err := base64.StdEncoding.DecodeString(got)
			if err != nil || !bytes.Equal(decoded, body[:want]) {
				t.Fatal(limit, len(decoded), err)
			}
		}
		if ex.Request.BodyTruncated != (want < len(body)) || ex.Response.BodyTruncated != (want < len(body)) {
			t.Fatal("truncation flag differs", limit)
		}
	}
}
