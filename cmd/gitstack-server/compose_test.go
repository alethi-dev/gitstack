package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The shipped compose.yaml gives the server longer to stop than its
// shutdown takes (the git drain, the HTTP shutdown, the mirror drain), so
// Docker's SIGKILL never cuts a push short on a down, a recreate or an
// upgrade. Docker's default is 10 seconds.
func TestComposeStopGracePeriodCoversTheDrain(t *testing.T) {
	body, err := os.ReadFile("../../compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	services := string(body)
	start := strings.Index(services, "\n  gitstack:\n")
	end := strings.Index(services, "\n  postgres:\n")
	if start < 0 || end < start {
		t.Fatal("compose.yaml has no gitstack service before postgres")
	}
	m := regexp.MustCompile(`(?m)^    stop_grace_period: (\S+)$`).FindStringSubmatch(services[start:end])
	if m == nil {
		t.Fatal("the gitstack service sets no stop_grace_period: Docker kills it after 10 seconds")
	}
	grace, err := time.ParseDuration(m[1])
	if err != nil {
		t.Fatalf("stop_grace_period %q: %v", m[1], err)
	}
	if shutdown := gitDrainGrace + 5*time.Second + mirrorDrainGrace; grace <= shutdown {
		t.Errorf("stop_grace_period %s; want more than the %s shutdown", grace, shutdown)
	}
	if !strings.Contains(services, "# https://gitstack.sh/docs/self-host-backups has the backup and restore steps.") {
		t.Error("compose.yaml does not point at the backups page")
	}
}
