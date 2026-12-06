//go:build mage

package main

import (
	"reflect"
	"testing"
)

func TestDBPeersLeavesOutOwnDatabases(t *testing.T) {
	out := "gst_httpapi_t1_ab\t12\ngitstack_sandbox_21000\t3\ngitstack_sandbox_22000\t2"
	peers, total := dbPeers(out, map[string]bool{"gitstack_sandbox_21000": true})
	if want := []string{"gst_httpapi_t1_ab (12)", "gitstack_sandbox_22000 (2)"}; !reflect.DeepEqual(peers, want) || total != 14 {
		t.Errorf("dbPeers = %v, %d; want %v, 14", peers, total, want)
	}
	if peers, total := dbPeers("", nil); peers != nil || total != 0 {
		t.Errorf("no clients: dbPeers = %v, %d", peers, total)
	}
}
