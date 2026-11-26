package core

import (
	"encoding/json"
	"testing"
)

func TestFailProducesRetriableFlag(t *testing.T) {
	r := Fail(ErrTimeout, "boom", true)
	if r.OK {
		t.Fatal("Fail must produce OK=false")
	}
	if r.Error == nil || r.Error.Code != ErrTimeout || !r.Error.Retriable {
		t.Fatalf("unexpected error payload: %+v", r.Error)
	}
}

func TestToolResultJSONShape(t *testing.T) {
	b, err := json.Marshal(OKResult(map[string]any{"id": 7}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ok":true,"data":{"id":7}}`
	if string(b) != want {
		t.Fatalf("got %s, want %s", b, want)
	}
}

func TestToolResultDataRawMessageNotEscaped(t *testing.T) {
	b, err := json.Marshal(OKResult(json.RawMessage(`{"a":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ok":true,"data":{"a":1}}`
	if string(b) != want {
		t.Fatalf("got %s, want %s", b, want)
	}
}

func TestWithUIDoesNotMutateOriginal(t *testing.T) {
	base := OKResult("x")
	withUI := base.WithUI("confirm", map[string]any{"q": "?"})
	if base.UI != nil {
		t.Fatal("WithUI must not mutate the receiver")
	}
	if withUI.UI == nil || withUI.UI.Kind != "confirm" {
		t.Fatalf("unexpected ui payload: %+v", withUI.UI)
	}
}
