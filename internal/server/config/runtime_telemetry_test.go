package config

import "testing"

func TestRuntimeTelemetryDefaults(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch: t.TempDir()}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.Telemetry.Enabled {
		t.Errorf("Enabled = true, want false")
	}
	if rt.Config.Telemetry.Endpoint != "" {
		t.Errorf("Endpoint = %q, want empty", rt.Config.Telemetry.Endpoint)
	}
	if rt.Config.Telemetry.Sample != 0 {
		t.Errorf("Sample = %v, want 0 (envconfig default bypassed at this layer)", rt.Config.Telemetry.Sample)
	}
}

func TestRuntimeTelemetryConfigured(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch:    t.TempDir(),
		TelemetryEnabled:  true,
		TelemetryEndpoint: " http://localhost:8000/v1/traces ",
		TelemetrySample:   0.25,
	}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if !rt.Config.Telemetry.Enabled {
		t.Errorf("Enabled = false, want true")
	}
	if rt.Config.Telemetry.Endpoint != "http://localhost:8000/v1/traces" {
		t.Errorf("Endpoint = %q, want trimmed full URL", rt.Config.Telemetry.Endpoint)
	}
	if rt.Config.Telemetry.Sample != 0.25 {
		t.Errorf("Sample = %v, want 0.25", rt.Config.Telemetry.Sample)
	}
}
