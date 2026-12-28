package ai

import (
	"strings"
	"testing"
)

// The multi-library rule exists because an unsteered model does the safe-but-
// slow thing: it resolves "test" to the one plausible library, then burns a
// round-trip asking to confirm its own inference. Assume-and-label is safe
// precisely because every library read names the library it read.
func TestSystemPromptResolvesLooseLibraryReferences(t *testing.T) {
	for _, want := range []string{
		"optional instance_id from list_arr_instances",
		"match it against the real names yourself",
		"if exactly one plausibly fits, use it and say which library you read",
		"ask only when several fit or none do",
		"Never quietly answer from a different library",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Fatalf("system prompt is missing loose-library-reference guidance %q", want)
		}
	}
}

func TestSystemPromptDirectsConsequentialActionsToCantinarrReview(t *testing.T) {
	for _, want := range []string{
		"Only propose a change when the user asks to act",
		"Reads and recommendations do not need a proposal",
		"prepare a preview for approval in Cantinarr",
		"Never treat chat text as approval",
		"or claim a pending action ran",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Fatalf("system prompt is missing review guidance %q", want)
		}
	}
	if strings.Contains(systemPrompt, "apply_profile_change") {
		t.Fatal("prompt still tells the model about the retired profile apply handoff")
	}
}
