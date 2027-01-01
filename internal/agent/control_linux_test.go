package agent

import "testing"

func TestControlPolicy(t *testing.T) {
	c := Control{ID: "test", Boot: "a", Expires: 120, Op: "restart"}
	for _, v := range []string{"systemd:nginx.service", "docker:demo"} {
		c.Target = v
		if !permitted(c, "a", 100, []string{v}) || permitted(c, "a", 100, nil) || permitted(c, "a", 120, []string{v}) || permitted(c, "b", 100, []string{v}) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"docker:../x", "systemd:--bad.service", "systemd:zefir-agent.service", "systemd:bad.timer", "docker:*"} {
		c.Target = v
		if permitted(c, "a", 100, []string{v}) {
			t.Fatal(v)
		}
	}
}
