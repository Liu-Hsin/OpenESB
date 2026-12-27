package netguard

import (
	"net"
	"strings"
	"testing"
)

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2606:4700:4700::1111", true},
		{"::ffff:8.8.8.8", true},
		{"0.0.0.0", false},
		{"10.1.2.3", false},
		{"100.64.0.1", false},
		{"100.127.255.254", false},
		{"127.0.0.1", false},
		{"169.254.169.254", false},
		{"172.16.0.1", false},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"192.88.99.1", false},
		{"192.168.1.1", false},
		{"198.18.0.1", false},
		{"198.19.255.254", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:10.0.0.1", false},
		{"64:ff9b::1", false},
		{"100::1", false},
		{"2001:db8::1", false},
		{"2002::1", false},
		{"fc00::1", false},
		{"fd00::1", false},
		{"fe80::1", false},
		{"ff02::1", false},
	}
	for _, tc := range cases {
		if got := IsPublicIP(net.ParseIP(tc.ip)); got != tc.want {
			t.Errorf("IsPublicIP(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
	if IsPublicIP(nil) {
		t.Error("IsPublicIP(nil) = true, want false")
	}
}

func TestValidateHost(t *testing.T) {
	cases := []struct {
		host         string
		allowPrivate bool
		wantErr      bool
	}{
		{"api.example.com", false, false},
		{"8.8.8.8", false, false},
		{"8.8.8.8", true, false},
		{"", false, true},
		{"localhost", true, true},
		{"LOCALHOST.", false, true},
		{"svc.localhost", false, true},
		{"svc.local", false, true},
		{"metadata", true, true},
		{"foo.metadata", false, true},
		{"metadata.google.internal", true, true},
		{"127.0.0.1", false, true},
		{"127.0.0.1", true, true},
		{"10.1.2.3", false, true},
		{"10.1.2.3", true, false},
		{"172.16.0.1", true, false},
		{"192.168.1.1", true, false},
		{"169.254.1.1", true, true},
		{"100.64.0.1", false, true},
		{"100.64.0.1", true, true},
		{"198.18.0.1", true, true},
		{"192.0.0.1", true, true},
		{"::1", true, true},
		{"fd00::1", false, true},
		{"fd00::1", true, false},
		{"fe80::1", true, true},
		{"64:ff9b::1", true, true},
		{"::ffff:127.0.0.1", true, true},
		{"::ffff:10.0.0.1", false, true},
		{"::ffff:10.0.0.1", true, false},
	}
	for _, tc := range cases {
		err := ValidateHost(tc.host, tc.allowPrivate)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateHost(%q, %v) err=%v, wantErr=%v", tc.host, tc.allowPrivate, err, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "SSRF blocked") {
			t.Errorf("ValidateHost(%q) error = %v, want SSRF blocked message", tc.host, err)
		}
	}
}
