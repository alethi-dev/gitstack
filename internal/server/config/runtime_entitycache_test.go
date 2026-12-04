package config

import "testing"

// GITSTACK_ENTITY_CACHE=off (or false, or 0) turns the entity cache off;
// unset or any other value leaves it on, so a typo never stops a server.
func TestEntityCacheKillSwitch(t *testing.T) {
	for v, off := range map[string]bool{
		"": false, "on": false, "true": false, "1": false, "of": false,
		"off": true, "OFF": true, " off ": true, "false": true, "0": true,
	} {
		if got := entityCacheOff(v); got != off {
			t.Errorf("GITSTACK_ENTITY_CACHE=%q: off = %v, want %v", v, got, off)
		}
	}
}
