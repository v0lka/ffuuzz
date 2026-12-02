package findingreport

import (
	"context"
	"strings"
	"testing"
)

func TestReportCustomizationIsTextAndBounded(t *testing.T) {
	for _, options := range []CampaignOptions{{ArtifactMode: "all"}, {Title: strings.Repeat("a", 201)}, {Author: "bad\nvalue"}, {SectionTitles: map[string]string{"config": "private"}}, {SectionTitles: map[string]string{"summary": "\u202eevil"}}} {
		if _, err := NormalizeCampaignOptions(options); err == nil {
			t.Fatal("invalid customization accepted", options)
		}
	}
	options := CampaignOptions{Format: "html", Title: `<script>alert(1)</script>`, Author: `<img src="https://invalid">`, Sections: []string{"summary"}, SectionTitles: map[string]string{"summary": "<b>Summary</b>"}}
	out, err := RenderCampaign(context.Background(), reportSnapshot(1), options)
	if err != nil || strings.Contains(out.Content, "<script>") || strings.Contains(out.Content, "<img ") || strings.Contains(out.Content, "<b>Summary") || !strings.Contains(out.Content, "&lt;script&gt;") {
		t.Fatal("custom text became active markup", err)
	}
}
