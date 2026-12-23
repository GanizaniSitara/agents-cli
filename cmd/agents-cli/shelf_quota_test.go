//go:build windows

package main

import "testing"

func TestShelfQuotaMatchesSubmittedPrompt(t *testing.T) {
	lines := []string{"› Fix this", "  on Windows", "", "■ You’ve hit your usage limit.", "try again tomorrow", "", "› unsent draft"}
	data := []byte(`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"Fix this on Windows"}]}}`)
	if got := shelfQuotaPrompt(lines); got != "Fix this on Windows" || got != shelfLastPrompt(data) {
		t.Fatal(got)
	}
}
