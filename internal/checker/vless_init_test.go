package checker

import (
	"testing"

	core "github.com/xtls/xray-core/core"
)

// Ensures the production import set is enough to start an instance
// (tests in this package must not register extra xray features for this file to be meaningful).
func TestVLESSInstanceStarts(t *testing.T) {
	cfg, err := BuildXrayConfig("vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@127.0.0.1:1?type=tcp&security=reality&pbk=Z84J2IelR9ch3k8VtlVhhs5ycBUlXA7wHBWcBrjqnAw&sni=a.com&flow=xtls-rprx-vision")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	_ = inst.Close()
}
