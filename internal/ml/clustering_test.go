package ml

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Identical finding metadata cannot explain these distinct body templates.
func TestResponseTemplatesDeterminismAndSeparation(t *testing.T) {
	docs := []Document{}
	for _, body := range []string{`{"message":"catalog product stock available"}`, `{"message":"catalog product stock available"}`, `{"message":"database query connection refused"}`, `{"message":"database query connection refused"}`, `<html>Traceback stack exception debug symbols</html>`} {
		docs = append(docs, Document{Body: []byte(body)})
	}
	a, err := Cluster(context.Background(), docs, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		b, e := Cluster(context.Background(), docs, 3, 0)
		if e != nil || !reflect.DeepEqual(a, b) {
			t.Fatal("nondeterministic result", e)
		}
	}
	if len(a.Sizes) != 3 || a.Assignments[0] != a.Assignments[1] || a.Assignments[2] != a.Assignments[3] || a.Assignments[0] == a.Assignments[2] || a.Assignments[4] == a.Assignments[0] || a.Assignments[4] == a.Assignments[2] {
		t.Fatal(a)
	}
	for _, d := range a.Distances {
		if d < 0 || d > 2 {
			t.Fatal(d)
		}
	}
}

func TestResponseClusterInsufficientAndLimits(t *testing.T) {
	for _, bodies := range [][]string{{}, {"one body"}, {"same words", "same words", "same words"}, {"1234", "5678", "9101"}} {
		docs := []Document{}
		for _, b := range bodies {
			docs = append(docs, Document{Body: []byte(b)})
		}
		r, err := Cluster(context.Background(), docs, 3, 42)
		if err != nil || len(r.Sizes) != 0 {
			t.Fatal(r, err)
		}
		for _, id := range r.Assignments {
			if id != -1 {
				t.Fatal("invented assignment")
			}
		}
	}
	r, err := Cluster(context.Background(), []Document{{Body: []byte(strings.Repeat("word ", MaxTokens+1))}}, 3, 42)
	if err != nil || r.Reasons[0] != "TOKEN_LIMIT" {
		t.Fatal(r, err)
	}
	if _, err := Cluster(context.Background(), []Document{{Body: make([]byte, MaxBodyBytes+1)}}, 3, 42); !errors.Is(err, ErrLimits) {
		t.Fatal(err)
	}
	if _, err := Cluster(context.Background(), make([]Document, 201), 3, 42); !errors.Is(err, ErrLimits) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Cluster(ctx, []Document{{Body: []byte("word")}}, 3, 42); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// A bounded vocabulary remains reproducible even when term frequencies tie.
func TestResponseClusterVocabularyBound(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 1300; i++ {
		b.WriteString(" term")
		b.WriteByte(byte('a' + i/676))
		b.WriteByte(byte('a' + i/26%26))
		b.WriteByte(byte('a' + i%26))
	}
	docs := []Document{{Body: []byte(b.String())}, {Body: []byte("alpha beta gamma")}, {Body: []byte("delta epsilon zeta")}}
	r, err := Cluster(context.Background(), docs, 3, 42)
	if err != nil || !r.VocabularyLimited || r.VocabularySize != MaxTerms {
		t.Fatal(r, err)
	}
}
