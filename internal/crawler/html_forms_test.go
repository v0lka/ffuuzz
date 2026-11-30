package crawler

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func extractedLinkStrings(base *url.URL, body []byte, scripts bool) []string {
	var links []string
	for link := range extractLinks(base, body, scripts, func() {}) {
		links = append(links, link.String())
	}
	return links
}

func TestStaticHTMLFormAndBaseSemantics(t *testing.T) {
	base, _ := url.Parse("https://example.test/page?before=1")
	for _, tc := range []struct{ name, body, want string }{
		{"query replacement", `<form action="/search?q=old"><input name="q" value="new"></form>`, "https://example.test/search?q=new"},
		{"select and textarea", `<form action="/search"><select name="scope"><option value="all" selected>All</option></select><textarea name="q">abc</textarea></form>`, "https://example.test/search?scope=all&q=abc"},
		{"first base", `<base href="/first/"><base href="/last/"><a href="item">Item</a>`, "https://example.test/first/item"},
		{"target only", `<base href="/first/"><base target="_blank"><a href="item">Item</a>`, "https://example.test/first/item"},
		{"target before href", `<base target="_blank"><base href="/first/"><a href="item">Item</a>`, "https://example.test/first/item"},
		{"empty first href", `<base href=""><base href="/last/"><a href="item">Item</a>`, "https://example.test/item"},
		{"missing action", `<base href="/else/"><form><input name="q" value="new"></form>`, "https://example.test/page?q=new"},
		{"query replaces oversized base query", `<base href="/base?q=` + strings.Repeat("x", maxCrawlURLBytes) + `"><a href="?q=short">Link</a>`, "https://example.test/base?q=short"},
		{"successful controls", `<form action="/search?old=1"><input type="checkbox" name="yes" checked><input type="checkbox" name="no"><input type="checkbox" name="empty" value="" checked><input name="disabled" disabled><input type="image" name="image"><select name="single"><option>  All  items </option><option value="second">Two</option></select><select name="multi" multiple><option value="a" selected>A</option><option value="b" selected disabled>B</option><optgroup disabled><option value="c" selected>C</option></optgroup><option value="d" selected>D</option></select></form>`, "https://example.test/search?yes=on&empty=&single=All+items&multi=a&multi=d"},
		{"interleaved duplicate controls", `<form action="/search?old=1" enctype="multipart/form-data"><input name="z" value="1"><select name="a"><option selected value="2">Two</option></select><input name="z" value="3"></form>`, "https://example.test/search?z=1&a=2&z=3"},
		{"ordered escaping and omitted controls", `<form action="/search"><input name="z z" value="one &amp; two"><input name="skip" disabled value="x"><textarea name="q">a+b</textarea><input name="z z" value="☃"></form>`, "https://example.test/search?z+z=one+%26+two&q=a%2Bb&z+z=%E2%98%83"},
		{"disabled fieldset", `<form action="/search"><fieldset disabled><legend><input name="keep" value="1"></legend><input name="skip" value="1"></fieldset><textarea name="q">one
 two</textarea></form>`, "https://example.test/search?keep=1&q=one%0D%0A+two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := extractedLinkStrings(base, []byte(tc.body), true)
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("got %v; want %s", got, tc.want)
			}
		})
	}
}

func TestLinkExtractionRejectsOversizedBaseExpansion(t *testing.T) {
	base, _ := url.Parse("https://example.test/page")
	body := `<base href="https://links.test/` + strings.Repeat("a", 64<<10) + `/">` +
		strings.Repeat(`<a href="child">x</a>`, 128) +
		`<a href="/root">root</a><a href="https://example.test/absolute">absolute</a>` +
		`<form><input name="q" value="ok"></form>`
	want := []string{"https://links.test/root", "https://example.test/absolute", "https://example.test/page?q=ok"}
	for _, withScripts := range []bool{false, true} {
		if got := extractedLinkStrings(base, []byte(body), withScripts); !reflect.DeepEqual(got, want) {
			t.Fatalf("scripts=%t: got %d links, want %d bounded links", withScripts, len(got), len(want))
		}
	}
}

func TestDiscoveryUsesOnlyInheritedDirectoryOfLongBase(t *testing.T) {
	base, _ := url.Parse("https://example.test/start")
	body := `<base href="/short/a%2Fb/` + strings.Repeat("x", maxCrawlURLBytes) + `">
		<a href="child?z=1&z=2#anchor">child</a><a href="?q=skip">long query target</a>
		<a href="#skip">long fragment target</a><form action="search"><input name="q" value="ok"></form>`
	want := []string{"https://example.test/short/a%2Fb/child?z=1&z=2#anchor", "https://example.test/short/a%2Fb/search?q=ok"}
	for _, scripts := range []bool{false, true} {
		if got := extractedLinkStrings(base, []byte(body), scripts); !reflect.DeepEqual(got, want) {
			t.Fatalf("scripts=%t: got %v, want %v", scripts, got, want)
		}
	}
}

func TestHTTPDiscoveryKeepsRedirectFirstAndCountsDuplicateCandidates(t *testing.T) {
	base, _ := url.Parse("https://example.test/start")
	resp := &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"next?"}, "Content-Type": {"text/html"}}}
	body := `<base href="/other/">` + strings.Repeat(`<a href="duplicate">x</a>`, 10000) + `<a href="past-limit">x</a>`
	count := 0
	limited := 0
	for link, redirect := range httpPageLinks(base, resp, []byte(body), true, func() { limited++ }) {
		want := "https://example.test/other/duplicate"
		if count == 0 {
			want = "https://example.test/next?"
		}
		if link.String() != want || redirect != (count == 0) {
			t.Fatalf("candidate %d: got %s, want %s", count, link, want)
		}
		count++
	}
	if count != 10001 {
		t.Fatalf("got %d candidates, want redirect plus 10000 HTML candidates", count)
	}
	if limited != 1 {
		t.Fatalf("reported %d cutoffs, want 1", limited)
	}
}
