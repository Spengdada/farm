//go:build windows

package netcheck

import "testing"

func TestDecodeWindowsRows(t *testing.T) {
	arr := []byte(`[{"ifIndex":1,"alias":"Ethernet","ip":"10.0.0.5","prefixOrigin":"Manual","dhcp":false,"connected":true,"default":true}]`)
	rows, err := decodeWindowsRows(arr)
	if err != nil || len(rows) != 1 || rows[0].Alias != "Ethernet" || rows[0].PrefixOrigin != "Manual" {
		t.Fatalf("array decode: %+v %v", rows, err)
	}
	one := []byte(`{"ifIndex":2,"alias":"WLAN","ip":"192.168.1.9","prefixOrigin":"Dhcp","dhcp":true,"connected":true}`)
	rows, err = decodeWindowsRows(one)
	if err != nil || len(rows) != 1 || rows[0].IP != "192.168.1.9" {
		t.Fatalf("single decode: %+v %v", rows, err)
	}
}
