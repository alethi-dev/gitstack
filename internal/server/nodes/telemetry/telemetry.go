// Package telemetrynode constructs the OpenTelemetry client as a graft
// dependency and, when enabled, fans the global slog logger out to both the
// existing handler (stderr JSON + PostHog exception capture) and the OTLP log
// bridge. Disabled (no GITSTACK_TELEMETRY_ENABLED, or neither a PostHog token
// nor a self-host collector in GITSTACK_TELEMETRY_OTLP_ENDPOINT) leaves the
// logger and providers untouched.
package telemetrynode

import (
	"context"
	"log/slog"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	analyticsnode "github.com/alethi-dev/gitstack/internal/server/nodes/analytics"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	"github.com/alethi-dev/gitstack/internal/server/telemetry"
)

const ID graft.ID = "telemetrynode"

type Output struct {
	Telemetry *telemetry.Telemetry
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		// Depend on analyticsnode so the slog capture wrapper is already
		// installed when we fan out — the fanout then feeds BOTH the wrapper
		// (stderr + exceptions) and the OTLP bridge.
		DependsOn: []graft.ID{serverconfig.ID, analyticsnode.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	// analyticsnode is an ordering-only dependency: its Run installs the slog
	// capture wrapper, and the fanout below layers on top of log.L(), so the
	// wrapper must already be in place. We consume no value from its Output.
	if _, err := graft.Dep[analyticsnode.Output](ctx); err != nil {
		return Output{}, err
	}
	tel, err := telemetry.New(ctx, telemetry.Config{
		Enabled:    cfg.Config.Telemetry.Enabled,
		Token:      cfg.Config.PostHog.APIKey,
		Host:       cfg.Config.PostHog.Host,
		Endpoint:   cfg.Config.Telemetry.Endpoint,
		SampleRate: cfg.Config.Telemetry.Sample,
		LogLevel:   cfg.Config.Telemetry.LogLevel,
	})
	if err != nil {
		return Output{}, err
	}
	if tel.Enabled() {
		log.Set(slog.New(slog.NewMultiHandler(log.L().Handler(), tel.LogHandler())))
		log.Info("opentelemetry enabled", "otlp_target", tel.Target())
		go func() {
			<-ctx.Done()
			_ = tel.Shutdown(context.Background()) // flush spans/metrics/logs
		}()
	}
	return Output{Telemetry: tel}, nil
}
