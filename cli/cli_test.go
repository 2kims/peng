package cli

import (
	"context"
	"strings"
	"testing"
)

func TestDispatch_NoArgs_ShowsHelpWithoutError(t *testing.T) {
	if err := Dispatch(context.Background(), nil); err != nil {
		t.Fatalf("dispatch with no args returned error: %v", err)
	}
}

func TestDispatch_HelpVariants(t *testing.T) {
	for _, arg := range []string{"help", "--help", "-h"} {
		if err := Dispatch(context.Background(), []string{arg}); err != nil {
			t.Errorf("dispatch %q returned error: %v", arg, err)
		}
	}
}

func TestDispatch_Version(t *testing.T) {
	if err := Dispatch(context.Background(), []string{"version"}); err != nil {
		t.Errorf("dispatch version: %v", err)
	}
	if err := Dispatch(context.Background(), []string{"--version"}); err != nil {
		t.Errorf("dispatch --version: %v", err)
	}
}

func TestDispatch_UnknownCommand_Errors(t *testing.T) {
	err := Dispatch(context.Background(), []string{"doSomething"})
	if err == nil {
		t.Fatal("expected error for unknown command")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("error message %q should mention 'unknown command'", err.Error())
	}
}

func TestDispatch_StubsReturnNotImplemented(t *testing.T) {
	// All commands are now implemented — left intentionally empty.
}
