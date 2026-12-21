package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/spengdada/farm/internal/netcheck"
)

// runHubCheckPublicIP 判断本机是否有固定公网 IPv4，供 hub init 前置检查和排查用。
func runHubCheckPublicIP(args []string) int {
	fs := flag.NewFlagSet("hub check-public-ip", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	rep := netcheck.CheckFixedPublicIPv4()
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(rep)
	} else {
		fmt.Println(rep.Summary)
	}
	if rep.OK {
		return 0
	}
	return 1
}
