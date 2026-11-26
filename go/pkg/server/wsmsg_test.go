package server

import (
	"encoding/json"
	"testing"
)

func TestDecodeInboundRejectsMissingType(t *testing.T) {
	if _, err := DecodeInbound([]byte(`{"foo":1}`)); err == nil {
		t.Fatal("expected error for missing type")
	}
}

func TestDecodeInboundPageHello(t *testing.T) {
	in, err := DecodeInbound([]byte(`{"type":"page.hello","clientId":"c1","sessionId":"s1","userToken":"tk","capabilities":["ui"],"page":{"route":"/orders","title":"订单"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.Type != MsgPageHello || in.ClientID != "c1" || in.SessionID != "s1" || in.UserToken != "tk" {
		t.Fatalf("unexpected inbound: %+v", in)
	}
	if in.Page == nil || in.Page.Route != "/orders" {
		t.Fatalf("unexpected page: %+v", in.Page)
	}
}

func TestDecodeInboundToolResult(t *testing.T) {
	in, err := DecodeInbound([]byte(`{"type":"tool.result","invokeId":"i1","result":{"ok":true,"data":{"x":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.InvokeID != "i1" || in.Result == nil || !in.Result.OK {
		t.Fatalf("unexpected inbound: %+v", in)
	}
	if string(in.Result.Data) != `{"x":1}` {
		t.Fatalf("unexpected data: %s", in.Result.Data)
	}
}

func TestEncodeOutboundToolInvoke(t *testing.T) {
	out := Outbound{
		Type:      MsgToolInvoke,
		InvokeID:  "i1",
		PageID:    "p1",
		Name:      "x.y",
		Args:      json.RawMessage(`{"a":1}`),
		TimeoutMs: 30000,
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		t.Fatal(err)
	}
	var back Outbound
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Type != MsgToolInvoke || back.InvokeID != "i1" || string(back.Args) != `{"a":1}` {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}
