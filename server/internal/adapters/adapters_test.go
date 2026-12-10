package adapters

import (
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/simonvetter/modbus"

	"smartfactory/internal/config"
	"smartfactory/internal/mqttauth"
	"smartfactory/internal/tags"
)

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestForward(t *testing.T) {
	cases := []struct {
		public bool
		by     string
		want   bool
	}{
		{false, "operator", true},
		{false, "mcp", true},
		{false, "visitor", false},
		{false, "auto", false},
		{true, "visitor", true},
		{true, "auto", true},
		{true, "operator", true},
	}
	for _, tc := range cases {
		if got := Forward(tc.public, tags.Command{By: tc.by}); got != tc.want {
			t.Errorf("Forward(public=%v, by=%q) = %v, want %v", tc.public, tc.by, got, tc.want)
		}
	}
}

func TestRegister(t *testing.T) {
	hub := tags.NewHub()
	hub.Source("plc-1", "modbus", "tcp://127.0.0.1:502", 2)
	register(hub, config.Source{
		Name:    "plc-1",
		Company: "huaduan",
		Plant:   "p1",
		Public:  false,
		Commands: []config.CmdBinding{
			{Asset: "HP-101", Cmd: "start"},
			{Company: "hetian", Plant: "p2", Asset: "MX-01", Cmd: "stop"},
			{Asset: "", Cmd: "start"}, // ignored: missing asset
		},
	})
	if !hub.Real("huaduan", "p1", "HP-101") {
		t.Fatal("expected huaduan/p1/HP-101 to be registered as real command target")
	}
	if !hub.Real("hetian", "p2", "MX-01") {
		t.Fatal("expected hetian/p2/MX-01 override to be registered as real command target")
	}
	if hub.Real("huaduan", "p1", "HP-999") {
		t.Fatal("unexpected target HP-999 marked real")
	}
}

func TestModbusPointValue(t *testing.T) {
	f32Bits := math.Float32bits(123.5)
	regs := registers{
		modbus.HOLDING_REGISTER: {
			0: uint16(0xFFFF), // int16(-1) / uint16(65535) / bool(true)
			1: 0,              // bool(false)
			2: 0x0001,         // int32/uint32 hi
			3: 0x0002,         // int32/uint32 lo -> 65538
			4: uint16(f32Bits >> 16),
			5: uint16(f32Bits & 0xFFFF),
		},
		modbus.INPUT_REGISTER: {
			10: 42,
		},
	}

	if w := width("float32"); w != 2 {
		t.Fatalf("width(float32)=%d, want 2", w)
	}
	if w := width("int16"); w != 1 {
		t.Fatalf("width(int16)=%d, want 1", w)
	}

	tests := []struct {
		name string
		pt   config.Point
		want any
	}{
		{"default int16", config.Point{Register: "holding", Address: 0}, float64(-1)},
		{"uint16", config.Point{Register: "", Address: 0, Kind: "uint16"}, float64(65535)},
		{"bool true", config.Point{Register: "holding", Address: 0, Kind: "bool"}, true},
		{"bool false", config.Point{Register: "holding", Address: 1, Kind: "bool"}, false},
		{"int32", config.Point{Register: "holding", Address: 2, Kind: "int32"}, float64(65538)},
		{"uint32", config.Point{Register: "holding", Address: 2, Kind: "uint32"}, float64(65538)},
		{"float32", config.Point{Register: "holding", Address: 4, Kind: "float32"}, float64(123.5)},
		{"input reg", config.Point{Register: "input", Address: 10, Kind: "uint16"}, float64(42)},
	}
	for _, tc := range tests {
		got, err := pointValue(nil, regs, tc.pt)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}

	if _, err := pointValue(nil, regs, config.Point{Register: "bogus"}); err == nil {
		t.Fatal("expected error for unknown register type")
	}
	if _, err := pointValue(nil, regs, config.Point{Register: "holding", Kind: "float64"}); err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestBrokerAuthACLAndCommandForwarding(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := tags.NewHub()
	reg, err := mqttauth.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })

	dev, cred, err := reg.Add("admin", "press-gateway", "token", mqttauth.Scope{
		Company: "huaduan",
		Plant:   "p1",
		Assets:  []string{"HP-101"},
	})
	if err != nil {
		t.Fatal(err)
	}

	addr := freeTCPAddr(t)
	broker, err := StartBroker(config.Broker{
		Listen: addr,
		Prefix: "sf",
		Public: false,
	}, hub, reg, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { broker.Close() })
	broker.CloseLocal()

	dial := func(clientID, user, pass string) (paho.Client, error) {
		opts := paho.NewClientOptions().
			AddBroker("tcp://" + addr).
			SetClientID(clientID).
			SetUsername(user).
			SetPassword(pass).
			SetConnectTimeout(2 * time.Second).
			SetAutoReconnect(false)
		cl := paho.NewClient(opts)
		tok := cl.Connect()
		tok.Wait()
		return cl, tok.Error()
	}

	// 1. Unauthenticated local client is refused once CloseLocal is set.
	if cl, err := dial("anon-local", "", ""); err == nil {
		cl.Disconnect(50)
		t.Fatal("expected unauthenticated local client to be rejected")
	}

	// 2. Wrong password for a registered device is refused.
	if cl, err := dial(dev.Name, dev.Name, "wrong-token"); err == nil {
		cl.Disconnect(50)
		t.Fatal("expected wrong device token to be rejected")
	}

	// 3. Valid token but mismatched client ID is refused (prevents session takeover).
	if cl, err := dial("spoofed-id", dev.Name, cred.Token); err == nil {
		cl.Disconnect(50)
		t.Fatal("expected mismatched client ID to be rejected")
	}

	// 4. Valid device connects with matching client ID + token.
	cl, err := dial(dev.Name, dev.Name, cred.Token)
	if err != nil {
		t.Fatalf("valid device failed to connect: %v", err)
	}
	defer cl.Disconnect(50)

	// Subscribe to its own command topic.
	cmdCh := make(chan []byte, 4)
	subTok := cl.Subscribe("sf/huaduan/p1/HP-101/cmd", 1, func(_ paho.Client, m paho.Message) {
		cmdCh <- append([]byte(nil), m.Payload()...)
	})
	subTok.Wait()
	if subTok.Error() != nil {
		t.Fatalf("subscribe own cmd topic: %v", subTok.Error())
	}

	// 5. Publishing to its own asset topic reaches tags.Hub.
	pubTok := cl.Publish("sf/huaduan/p1/HP-101/temp", 1, false, "84.5")
	pubTok.Wait()
	if pubTok.Error() != nil {
		t.Fatalf("publish own topic: %v", pubTok.Error())
	}
	deadline := time.Now().Add(2 * time.Second)
	var ownTags []tags.Tag
	for time.Now().Before(deadline) {
		ownTags = hub.Last("huaduan", "p1", "HP-101")
		if len(ownTags) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(ownTags) != 1 || ownTags[0].Field != "temp" {
		t.Fatalf("expected 1 temp tag on HP-101, got %+v", ownTags)
	}

	// 6. Visitor command on private broker is NOT forwarded; operator command IS forwarded.
	hub.Command(tags.Command{Company: "huaduan", Plant: "p1", Asset: "HP-101", Cmd: "stop", By: "visitor"})
	select {
	case msg := <-cmdCh:
		t.Fatalf("visitor command should not reach private broker, got %s", msg)
	case <-time.After(150 * time.Millisecond):
	}

	arg := 1.25
	hub.Command(tags.Command{Company: "huaduan", Plant: "p1", Asset: "HP-101", Cmd: "speed", Arg: &arg, By: "operator"})
	select {
	case msg := <-cmdCh:
		var got map[string]any
		if err := json.Unmarshal(msg, &got); err != nil {
			t.Fatalf("bad command payload %s: %v", msg, err)
		}
		if got["cmd"] != "speed" || got["by"] != "operator" || got["arg"] != 1.25 {
			t.Fatalf("unexpected command payload: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for operator command on MQTT (connected=%v)", cl.IsConnected())
	}

	// 7. Publishing to another asset's topic is blocked by ACL and must never reach Hub.
	cl.Publish("sf/huaduan/p1/HP-999/temp", 1, false, "99.9").Wait()
	time.Sleep(80 * time.Millisecond)
	if foreign := hub.Last("huaduan", "p1", "HP-999"); len(foreign) != 0 {
		t.Fatalf("ACL failed: foreign asset HP-999 received tags %+v", foreign)
	}
}
