// Package analyticsnode wires the PostHog analytics client as a graft
// dependency and installs the slog capture wrapper so Error-level logs
// become PostHog exceptions. With no GITSTACK_POSTHOG_API_KEY the
// client is disabled and the logger is left untouched.
package analyticsnode

import (
	"context"
	"log/slog"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
)

const ID graft.ID = "analyticsnode"

type Output struct {
	Client *analytics.Client
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	client := analytics.New(cfg.Config.PostHog.APIKey, cfg.Config.PostHog.Host)
	if client.Enabled() {
		log.Set(slog.New(analytics.NewSlogCaptureHandler(log.L().Handler(), client)))
		log.Info("posthog analytics enabled", "host", cfg.Config.PostHog.Host)
		go func() {
			<-ctx.Done()
			_ = client.Close() // flush the batch queue on shutdown
		}()
	}
	return Output{Client: client}, nil
}
