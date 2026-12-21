package netcheck

import "testing"

func TestParseIfcfgLinux(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want Verdict
	}{
		{"dhcp", "BOOTPROTO=dhcp\nIPADDR=10.0.0.5\n", Dynamic},
		{"static", "BOOTPROTO=none\nIPADDR=10.0.0.5\n", Static},
		{"static-bootproto", "BOOTPROTO=static\n", Static},
		{"quoted", "BOOTPROTO=\"dhcp\"\n", Dynamic},
		{"unknown", "DEVICE=eth0\n", Unknown},
	}
	for _, c := range cases {
		got, _ := parseIfcfgLinux(c.in)
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestParseDebianInterfaces(t *testing.T) {
	in := "auto eth0\niface eth0 inet dhcp\n"
	if v, _ := parseDebianInterfaces(in, "eth0"); v != Dynamic {
		t.Fatalf("dhcp: got %q", v)
	}
	if v, _ := parseDebianInterfaces(in, "eth1"); v != Unknown {
		t.Fatalf("other iface: got %q", v)
	}
}

func TestParseNetplan(t *testing.T) {
	in := []byte(`network:
  version: 2
  ethernets:
    eth0:
      dhcp4: true
`)
	if v, _ := parseNetplan(in, "eth0"); v != Dynamic {
		t.Fatalf("dhcp4 true: got %q", v)
	}
	in2 := []byte(`network:
  ethernets:
    eth0:
      dhcp4: false
      addresses: [10.0.0.5/24]
`)
	if v, _ := parseNetplan(in2, "eth0"); v != Static {
		t.Fatalf("static: got %q", v)
	}
}

func TestParseNetworkd(t *testing.T) {
	in := "[Match]\nName=eth0\n\n[Network]\nDHCP=yes\n"
	if v, _ := parseNetworkd(in, "eth0"); v != Dynamic {
		t.Fatalf("networkd dhcp: got %q", v)
	}
	in2 := "[Match]\nName=eth*\n\n[Network]\nAddress=10.0.0.5/24\n"
	if v, _ := parseNetworkd(in2, "eth0"); v != Static {
		t.Fatalf("networkd static: got %q", v)
	}
}

func TestParseNetworkManager(t *testing.T) {
	in := "[connection]\ninterface-name=eth0\n\n[ipv4]\nmethod=auto\n"
	if v, _ := parseNetworkManager(in, "eth0"); v != Dynamic {
		t.Fatalf("nm auto: got %q", v)
	}
	in2 := "[connection]\ninterface-name=eth0\n\n[ipv4]\nmethod=manual\n"
	if v, _ := parseNetworkManager(in2, "eth0"); v != Static {
		t.Fatalf("nm manual: got %q", v)
	}
}

func TestParseDefaultRoute(t *testing.T) {
	in := []byte(`Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0100000A	0003	0	0	100	00000000	0	0	0
eth0	0000000A	00000000	0001	0	0	100	0000FFFF	0	0	0
`)
	if got := parseDefaultRoute(in); got != "eth0" {
		t.Fatalf("default route = %q", got)
	}
}

func TestParseIPRouteProto(t *testing.T) {
	out := "default via 192.0.2.1 dev eth0 proto dhcp src 192.0.2.14 metric 100\n"
	if v, _ := parseIPRouteProto(out, "eth0"); v != Dynamic {
		t.Fatalf("route dhcp: got %q", v)
	}
	if v, _ := parseIPRouteProto(out, "eth1"); v != Unknown {
		t.Fatalf("other iface: got %q", v)
	}
}
