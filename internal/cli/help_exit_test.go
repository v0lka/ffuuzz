package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestMaintenanceAndDesktopHelpDoNotReportExecutionFailure(t *testing.T) {
	for _, command := range []string{"storage", "desktop"} {
		var output, diagnostic bytes.Buffer
		if code := New(&output, &diagnostic).Run([]string{command, "-h"}); code != 0 {
			t.Fatal(command, code, diagnostic.String())
		}
		if strings.Contains(output.String(), "INVALID_DESKTOP_PROFILE") || !strings.Contains(diagnostic.String(), "Usage") {
			t.Fatal("help emitted a host failure", output.String(), diagnostic.String())
		}
	}
}
