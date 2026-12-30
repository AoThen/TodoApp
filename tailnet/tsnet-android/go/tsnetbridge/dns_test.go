package tsnetbridge

import (
	"encoding/json"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
	"tailscale.com/types/dnstype"
)

func TestParseDNSAddresses(t *testing.T) {
	name := dnsmessage.MustNewName("nas.home.arpa.")
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, Response: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{
		Name:  name,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.StartAnswers(); err != nil {
		t.Fatal(err)
	}
	if err := b.AResource(dnsmessage.ResourceHeader{
		Name:  name,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
		TTL:   60,
	}, dnsmessage.AResource{A: [4]byte{192, 168, 50, 10}}); err != nil {
		t.Fatal(err)
	}
	if err := b.AAAAResource(dnsmessage.ResourceHeader{
		Name:  name,
		Type:  dnsmessage.TypeAAAA,
		Class: dnsmessage.ClassINET,
		TTL:   60,
	}, dnsmessage.AAAAResource{AAAA: [16]byte{0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	ips, err := parseDNSAddresses(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 2 || ips[0] != "192.168.50.10" || ips[1] != "fd00::1" {
		t.Fatalf("ips = %#v, want [192.168.50.10 fd00::1]", ips)
	}
}

// buildDNSTestResponse assembles an A + AAAA response for view tests.
func buildDNSTestResponse(t *testing.T) []byte {
	t.Helper()
	name := dnsmessage.MustNewName("nas.home.arpa.")
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, Response: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{
		Name:  name,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.StartAnswers(); err != nil {
		t.Fatal(err)
	}
	if err := b.AResource(dnsmessage.ResourceHeader{
		Name:  name,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
		TTL:   60,
	}, dnsmessage.AResource{A: [4]byte{192, 168, 50, 10}}); err != nil {
		t.Fatal(err)
	}
	if err := b.AAAAResource(dnsmessage.ResourceHeader{
		Name:  name,
		Type:  dnsmessage.TypeAAAA,
		Class: dnsmessage.ClassINET,
		TTL:   60,
	}, dnsmessage.AAAAResource{AAAA: [16]byte{0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDnsQueryView(t *testing.T) {
	raw := buildDNSTestResponse(t)
	resolvers := []*dnstype.Resolver{{Addr: "10.0.0.1"}}
	out, err := dnsQueryView(raw, resolvers)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Bytes     string   `json:"bytes"`
		Resolvers []string `json:"resolvers"`
		Ips       []string `json:"ips"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Ips) != 2 || view.Ips[0] != "192.168.50.10" || view.Ips[1] != "fd00::1" {
		t.Errorf("ips = %v; want [192.168.50.10 fd00::1]", view.Ips)
	}
	if len(view.Resolvers) != 1 || view.Resolvers[0] != "10.0.0.1" {
		t.Errorf("resolvers = %v; want [10.0.0.1]", view.Resolvers)
	}
	if view.Bytes == "" {
		t.Error("bytes should carry the base64 raw response")
	}
}

func TestDnsQueryViewUnparseable(t *testing.T) {
	out, err := dnsQueryView([]byte("not-a-dns-response"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Resolvers []string `json:"resolvers"`
		Ips       []string `json:"ips"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatal(err)
	}
	if view.Ips == nil {
		t.Error("ips must be an empty array, not null")
	}
	if view.Resolvers == nil {
		t.Error("resolvers must be an empty array, not null")
	}
}
