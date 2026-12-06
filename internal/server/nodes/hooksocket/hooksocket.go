// Package hooksocketnode wires the push hooks' unix-socket server: the
// git-side handler (hooks/socket) over the app's in-process callbacks
// (gitcallbacks), which hold every app concern the push path touches.
package hooksocketnode

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/cievents"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	activitynode "github.com/alethi-dev/gitstack/internal/server/nodes/activity"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	eventbusnode "github.com/alethi-dev/gitstack/internal/server/nodes/eventbus"
	githubappnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubapp"
	gitservernode "github.com/alethi-dev/gitstack/internal/server/nodes/gitserver"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	registrystore "github.com/alethi-dev/gitstack/internal/server/nodes/registrystore"
	reposizesnode "github.com/alethi-dev/gitstack/internal/server/nodes/reposizes"
	settingsnode "github.com/alethi-dev/gitstack/internal/server/nodes/settings"
	"github.com/alethi-dev/gitstack/internal/server/nodes/storagenode"
	"github.com/alethi-dev/gitstack/internal/server/policyevals"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

const ID graft.ID = "hooksocket"

type Output struct {
	Server   *http.Server
	Listener net.Listener
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, eventbusnode.ID, registrystore.ID, githubappnode.ID, gitservernode.ID, reposizesnode.ID, activitynode.ID, storagenode.ID, readynode.ID, settingsnode.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	dbn, err := graft.Dep[dbnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	bus, err := graft.Dep[eventbusnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	reg, err := graft.Dep[registrystore.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	ghApp, err := graft.Dep[githubappnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	gs, err := graft.Dep[gitservernode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	sizes, err := graft.Dep[reposizesnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	act, err := graft.Dep[activitynode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	st, err := graft.Dep[storagenode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	serverSettings, err := graft.Dep[settingsnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	rg, err := graft.Dep[readynode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	ln, err := socket.Listen(cfg.Config.Socket)
	if err != nil {
		return Output{}, err
	}
	// The receive hooks reach this socket with one curl call; without
	// curl they start the server binary, which works but costs a process
	// start a hook (stubs.InstallBareStubs).
	if _, err := exec.LookPath("curl"); err != nil {
		log.Warn("hook socket: curl is not on PATH; the pre-receive and post-receive hooks start the server binary instead")
	}
	// The plan resolver backs the namespace-read-only reject (#184); the
	// users store backs the site-admin exemption. Both are cheap wrappers
	// around the shared dbnode pool (Cacheable, so this is the same *sql.DB
	// the httpapi node's own resolver uses). A second Resolver here is
	// intentional: it is a stateless query wrapper, not a cache, so there is
	// no consistency cost to a second instance. The same holds for the
	// sync meter, whose persisted count is authoritative and shared with
	// the HTTP node's mirror-event writes.
	// Integration tokens push within their scopes (tags, branches), and
	// what they push is audited.
	intStore := integrations.NewStore(dbn.Read, dbn.DB, cfg.Token)
	billingStore := billing.NewStore(dbn.DB)
	cb := gitcallbacks.New(cfg.Config, gitcallbacks.Deps{
		Integrations: intStore,
		Audit:        adminstate.NewAuditWriter(dbn.DB),
		Repos:        reg.Store,
		// Memoized per hook request (reqmemo) and kept across requests in
		// the cache of app entities, as the repo store is.
		Users: users.Memoized(users.Cached(users.NewSQLiteStoreRW(dbn.Read, dbn.DB), dbn.Cache)),
		// An org member writes to the org's repos without a grant.
		OrgMembers: registry.MemoizedOrgMembers(registry.CachedOrgMembers(registry.NewOrgMemberSQLiteStoreRW(dbn.Read, dbn.DB), dbn.Cache)),
		// One read of the plan state a namespace; the hooks ignore the grace
		// deadline it reads.
		Resolver: billing.NewResolver(billingStore, false).WithTrials(billingStore, serverSettings.Store.PrivateTrialOn).Cached(dbn.Cache).Memoized(),
		Bus:      bus.Bus,
		Mirror:   ghApp.Mirror,
		Meter:    syncmeter.New(dbn.DB),
		Provider: ghApp.Provider,
		Git:      gs.GitHub,
		Sizes:    sizes.Store,
		Measure:  storage.GitMeasurer{Git: gs.Lifecycle, Repos: reg.Store},
		Activity: act.Recorder,
		Commits:  act.Commits,
		// Lanes: a new account's lane pushes are capped per day, and a user
		// a repo's owners blocked cannot push to it.
		NewAccounts: newaccount.New(dbn.DB, newaccount.Limits{
			Pushes: cfg.Config.Limits.NewAccountDailyPushes, Comments: cfg.Config.Limits.NewAccountDailyComments}),
		Moderation: moderation.New(dbn.DB),
		// A push that moves a pinned automerge's tip turns it off.
		Automerge: automerge.NewStoreRW(dbn.Read, dbn.DB),
		// A repo with a [vouch] policy takes lane pushes only from the
		// accounts its trust list lets in.
		Vouch: vouch.New(vouch.Config{Settings: gs.Settings, Reads: gs.Reads, Repos: reg.Store,
			Accounts: vouch.NewAccounts(dbn.Read), PublicURL: cfg.Config.PublicURL}),
		// A push to a [ci] branch or of a [ci] tag queues its builds; the
		// HTTP node's ci-deliver job sends them.
		CIEvents: &cievents.Queue{
			Integrations: intStore,
			Requests:     cirequests.NewStore(dbn.Read, dbn.DB),
			Settings:     gs.Settings,
			Reads:        gs.Reads,
		},
		// A push queues its stack for the HTTP node's policy-eval job,
		// which runs policy.star on its reviews and plans their checks.
		PolicyEvals: policyevals.NewStore(dbn.Read, dbn.DB),
		// A push of the base branch, a tag or another branch queues its
		// push(p); the HTTP node's push-policy job evaluates it.
		PushPolicy: &pushpolicy.Queue{Store: pushpolicy.NewStore(dbn.Read, dbn.DB)},
		// A push's manifest links its stack to the issues it names under
		// fixes. Linking resolves references by syntax only, so the
		// trackers here read and write nothing; a link an HTTP tracker
		// is owed is queued, and the HTTP node's issue-close job sends it.
		Issues: issues.New(dbn.Read, dbn.DB, intStore, connect.Trackers{githubissues.Kind: githubissues.Tracker{},
			gitstackissues.Kind: &gitstackissues.Tracker{}, httptracker.Kind: httptracker.Tracker{}}),
	})
	// Under the storage core, the replay of a push whose post-receive
	// never ran does post-receive's work with these callbacks, as the
	// hooks below do.
	if st.Core != nil {
		st.Core.SetCallbacks(cb)
	}
	mux := http.NewServeMux()
	// The cloud storage core's commit step: it answers 503 while the core
	// is not installed (storagecore.Install), and nothing calls it then.
	mux.HandleFunc("POST "+storagecore.HookPath, storagecore.ServeCommitStep)
	// The socket is served from the start, before the ready gate opens
	// (serve's main): the route above answers the boot work's own git
	// and needs only the storage node. The push hooks read the app
	// database, so they wait behind the gate like every HTTP request; no
	// push reaches them before it opens, since HTTP is gated too.
	mux.Handle("/", gatePushHooks(rg.Gate.Ready, socket.NewHandler(cfg.Config, cb)))
	return Output{
		Server:   &http.Server{Handler: mux},
		Listener: ln,
	}, nil
}

// startingMsg is what a push hook prints while the server is starting.
const startingMsg = "remote: the server is starting; try again shortly\n"

// gatePushHooks holds the push hooks while ready reports the gate closed:
// a 503 in the hooks' own response shape, which the hook prints and exits
// on, refusing the push. For the binary (hookcli.Run) that is a
// socket.Response, since the gate's own holding answer is plain text,
// which it cannot decode; for a curl stub (hookcli.CurlPath) it is the
// message as the body, which the stub prints.
func gatePushHooks(ready func() bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ready() {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, hookcli.CurlPath("")) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, startingMsg)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(socket.Response{Stderr: startingMsg, ExitCode: 1})
	})
}
