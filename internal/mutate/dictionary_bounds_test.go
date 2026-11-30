package mutate

import (
	"fmt"
	"testing"

	"ffuuzz/internal/model"
)

func TestTrafficDictionaryIsBoundedWithoutRestrictingExplicitValues(t *testing.T) {
	d := NewDictionary()
	for i := 0; i < 10000; i++ {
		ex := model.Exchange{Request: model.RequestData{Path: "/stable", Headers: map[string][]string{"X-Example": {fmt.Sprint(i)}}}}
		d.ExtractFromTraffic([]model.RecordingSession{{Entries: []model.Exchange{ex}}})
	}
	if got := len(d.ValuesForHeader("/stable", "x-example")); got != maxExtractedPerHeader {
		t.Fatal("unbounded or empty sampling", got)
	}
	for i := 0; i < 10000; i++ {
		ex := model.Exchange{Request: model.RequestData{Path: "/stable", Headers: map[string][]string{fmt.Sprintf("X-Sample-%d", i): {"value"}}}}
		d.ExtractFromTraffic([]model.RecordingSession{{Entries: []model.Exchange{ex}}})
	}
	if d.extractedValues != maxExtractedValues || d.extractedBytes > maxExtractedBytes {
		t.Fatal("global sampling budget escaped", d.extractedValues, d.extractedBytes)
	}
	d.AddForEndpoint("/stable", "x-example", []string{"explicit value"})
	if got := d.ValuesForHeader("/stable", "x-example"); got[len(got)-1] != "explicit value" {
		t.Fatal("explicit dictionary was restricted")
	}
}
