package agentapi

import (
	"net"
	"strings"
	"testing"
)

func TestTheAnswerNamesTheServiceAndThePort(t *testing.T) {
	b := response(net.IPv4(192, 168, 1, 20), 8093)
	if len(b) < 12 || b[7] != 4 {
		t.Fatalf("header = %v", b[:12])
	}
	if !strings.Contains(string(b), "_tvpatcher") || !strings.Contains(string(b), "TV Patcher") {
		t.Fatalf("answer = %q", b)
	}
	if q := encodeName(ServiceType); q[0] != 10 || string(q[1:11]) != "_tvpatcher" {
		t.Fatalf("name = %q", q)
	}
}

func TestAskedRecognisesAQuestionForTheService(t *testing.T) {
	q := append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, encodeName(ServiceType)...)
	q = append(q, 0, typePTR, 0x80, classIN) // a QU question: answer straight back to me
	if unicast, ok := asked(q); !ok || !unicast {
		t.Fatalf("asked = %v %v", unicast, ok)
	}
	other := append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, encodeName("_http._tcp.local")...)
	other = append(other, 0, typePTR, 0, classIN)
	if _, ok := asked(other); ok {
		t.Fatal("answered a question about another service")
	}
}

// Another mDNS responder (avahi) usually holds port 5353 on the host, so sharing it has to work.
func TestTwoRespondersCanShareThePort(t *testing.T) {
	ctx := t.Context()
	if err := Advertise(ctx, 8093); err != nil {
		t.Skip("no multicast here: ", err)
	}
	if err := Advertise(ctx, 8094); err != nil {
		t.Fatalf("the second responder could not bind: %v", err)
	}
}
