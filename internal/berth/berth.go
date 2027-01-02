package berth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers pgx
	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/internal/adapter/audit"
	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/fetch"
	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/adapter/limits"
	"github.com/luminyra/berth/internal/adapter/machines"
	"github.com/luminyra/berth/internal/adapter/oauth"
	"github.com/luminyra/berth/internal/adapter/persistence"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/berth/internal/adapter/remote"
	"github.com/luminyra/berth/internal/adapter/runtime"
	"github.com/luminyra/berth/internal/adapter/secrets"
	"github.com/luminyra/berth/internal/adapter/webhooks"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/port/mcp"
	"github.com/luminyra/berth/internal/port/pages"
	"github.com/luminyra/berth/internal/port/rpc"
	"github.com/luminyra/cask"
	"github.com/luminyra/hail"
	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/obs/otelcask"
	"github.com/luminyra/obs/oteltrans"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/seal"
	"github.com/luminyra/seal/safe"
	"github.com/luminyra/silo"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/tick"
	"github.com/luminyra/trans"
	transclient "github.com/luminyra/trans/client"
	"github.com/luminyra/trans/rest"
	"github.com/luminyra/trans/rpc/mw"
	"github.com/luminyra/wake"
	ward "github.com/luminyra/ward/sdk/go"
)

// Options are the parts of Run that a test or a main function chooses.
type Options struct {
	// Version is reported in telemetry and to MCP clients.
	Version string
	// Log receives the log; nil means standard error.
	Log io.Writer
	// Lookup reads the environment; nil means os.LookupEnv.
	Lookup func(string) (string, bool)
	// Started, when set, is called once every listener accepts, with the
	// bound address of each: "http", "grpc", "pages" and "internal".
	Started func(map[string]net.Addr)
}

// Run serves until ctx ends. args are the command-line arguments.
func Run(ctx context.Context, args []string, o Options) (err error) {
	out := o.Log
	if out == nil {
		out = os.Stderr
	}
	cfg, err := Load(args, o.Lookup, out)
	if err != nil {
		return err
	}
	base := sl.New(out, cfg.Log, telemetry.LogMiddleware())
	var closers []func(context.Context) error
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		for _, closer := range slices.Backward(closers) {
			err = errors.Join(err, closer(ctx))
		}
	}()
	app, err := assemble(ctx, cfg, o, base, func(fn func(context.Context) error) { closers = append(closers, fn) })
	if err != nil {
		return err
	}
	return app.Run(ctx)
}

// assemble builds the process. onClose collects what to release after it
// ran.
func assemble(ctx context.Context, cfg Config, o Options, base *slog.Logger, onClose func(func(context.Context) error)) (*srv.App, error) {
	tc := cfg.Telemetry
	tc.Prometheus = tc.Prometheus || !cfg.Internal.Disabled
	ins, err := telemetry.Setup(ctx, tc, telemetry.WithService("berth", o.Version), telemetry.WithErrorLogger(base))
	if err != nil {
		return nil, fmt.Errorf("telemetry: %w", err)
	}
	onClose(ins.Shutdown)
	logger := slog.New(ins.LogHandler(base.Handler()))
	slog.SetDefault(logger)

	db, err := cask.Open("pgx", cfg.Database, cask.Config{Dialect: cask.Postgres, Hook: otelcask.Hook(ins)})
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	onClose(func(context.Context) error { return db.Close() })

	keyring, err := safe.ParseKeyring(cfg.Secrets.Keyring)
	if err != nil {
		return nil, srv.UsageError(fmt.Errorf("secrets.keyring: %w", err))
	}
	sealer := secrets.Sealer{K: keyring}

	// Everything berth fetches for plugins, from registries to remote
	// servers and sign-ins, goes through a guard against private networks.
	guard, err := transclient.NewGuard(transclient.GuardConfig{Allow: cfg.Network.Allow})
	if err != nil {
		return nil, srv.UsageError(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	outbound := guard.Client(transport)
	outbound.Timeout = 2 * time.Minute
	// Remote servers follow no redirect: Go keeps a custom credential
	// header, such as X-Api-Key, across hosts, and 307 and 308 replay the
	// request's body there too.
	remoteClient := guard.Client(transport.Clone())
	remoteClient.Timeout = 2 * time.Minute
	remoteClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Webhooks follow no redirect: one would carry the signed payload
	// wherever it points.
	webhookClient := guard.Client(transport.Clone())
	webhookClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	var store plugins.Blobs
	if b := cfg.Storage.Bucket; b != nil {
		client, err := silo.New(*b)
		if err != nil {
			return nil, fmt.Errorf("storage: %w", err)
		}
		store = blobs.Silo{C: client, Prefix: cfg.Storage.Prefix}
	} else {
		store = blobs.Dir(cfg.Storage.Dir)
	}

	queue, err := hail.NewQueue(db.Pool(), hail.QueueConfig{Table: "berth_webhooks", TxOf: db.TxOf})
	if err != nil {
		return nil, err
	}
	auditStore, err := wake.NewSQL(db, wake.SQLConfig{Table: "berth_audit"})
	if err != nil {
		return nil, err
	}
	recorder, err := wake.New(auditStore, wake.Options{Chain: true})
	if err != nil {
		return nil, err
	}
	auditLog := &audit.Wake{R: recorder}

	limiter, err := limits.New(db, cfg.Limits.PerMinute, cfg.Limits.Burst)
	if err != nil {
		return nil, srv.UsageError(fmt.Errorf("limits: %w", err))
	}

	pool, tickets, err := hostedRuntime(cfg, logger, db, keyring)
	if err != nil {
		return nil, err
	}
	router := runtime.Router{Remote: remote.New(remoteClient, o.Version)}
	var inspector plugins.Inspector
	if pool != nil {
		router.Hosted, inspector = pool, pool
		onClose(func(context.Context) error { return pool.Close() })
	}

	bridgeKey, _ := cfg.Secrets.bridgeKey()
	ring, err := seal.NewKeyRing(seal.SigningKey{ID: "bridge", Algorithm: "HS256", Secret: bridgeKey})
	if err != nil {
		return nil, err
	}
	public := strings.TrimSuffix(cfg.HTTP.PublicURL, "/")
	signer, err := seal.NewSigner(seal.SignerConfig{Issuer: public, Keys: ring, MaxTTL: time.Hour})
	if err != nil {
		return nil, err
	}
	bridgeVerifier, err := seal.NewVerifier(seal.VerifierConfig{Issuer: public, Audience: []string{public}, Algorithms: []string{"HS256"}, Keys: ring})
	if err != nil {
		return nil, err
	}

	policies := map[string]plugins.AppPolicy{}
	for _, a := range cfg.Apps {
		perm, _ := plugin.ParsePermission(a.DefaultPermission)
		policies[a.ID] = plugins.AppPolicy{Open: a.Plugins == "open", DefaultPermission: perm, ReturnURLs: a.ReturnURLs}
	}
	endpoints := appEndpoints(cfg)
	pagesURL := strings.TrimSuffix(cfg.Pages.PublicURL, "/")
	catalog := persistence.New(db)
	options := plugins.Options{
		Store: catalog, Blobs: store, Sealer: sealer, Fetcher: fetch.HTTP{Client: outbound},
		Runtime: router, Inspector: inspector, OAuth: oauth.Client{HTTP: remoteClient, Name: "berth", Registrations: cfg.OAuthClients},
		Notifier: webhooks.Queue{Q: queue}, Hooks: webhooks.Queue{Q: queue}, Audit: auditLog, IDs: ids.V7{},
		Pages: secrets.Pages{Signer: signer, Audience: public, TTL: cfg.Pages.TokenTTL}, PagesURL: pagesURL, BridgeURL: public + "/v1/bridge",
		Limits: limiter, Apps: policies, CallbackURL: public + "/oauth/callback",
		ApprovalTTL: cfg.Approvals.TTL, ApprovalReuse: cfg.Approvals.Reuse,
		ApprovalKeep: cfg.Approvals.Keep, MaxPending: cfg.Approvals.MaxPending, MaxPackage: cfg.Market.MaxPackage,
		Version: o.Version, MCPHosts: cfg.HTTP.MCPHosts, Logger: logger,
	}
	if pool != nil {
		options.HostedEvent = pool.Event
	}
	service, err := plugins.New(options)
	if err != nil {
		return nil, err
	}

	dispatcher, err := hail.NewDispatcher(queue, webhooks.Resolver{Apps: endpoints, Hook: func(ctx context.Context, id string) (webhooks.Hook, error) {
		h, err := service.HookOf(ctx, id)
		if errors.Is(err, plugin.ErrNotFound) {
			return webhooks.Hook{}, hail.ErrNoEndpoint
		}
		return webhooks.Hook{URL: h.URL, Secret: h.Secret, Events: h.Events}, err
	}}, hail.DispatcherConfig{Logger: logger, Send: webhooks.Send((&hail.Sender{Client: webhookClient, UserAgent: "berth"}).Send, service.DeliverHosted)})
	if err != nil {
		return nil, err
	}

	vc := ward.VerifierConfig{
		Issuer: cfg.Auth.Issuer, Apps: cfg.AppIDs(), JWKSURL: cfg.Auth.JWKSURL, JWKS: cfg.Auth.JWKS, Leeway: cfg.Auth.Leeway,
		GatewaySecrets: cfg.Auth.GatewaySecrets,
	}
	verifier, err := ward.NewVerifier(vc)
	if err != nil {
		return nil, srv.UsageError(fmt.Errorf("auth: %w", err))
	}
	// Every service behind the gateway holds its secret, so its word makes
	// no administrator or operator: the console takes ward's tokens alone.
	vc.GatewaySecrets = nil
	consoles := map[string]string{}
	vc.Apps = cfg.AppIDs()
	for _, a := range cfg.Apps {
		if a.ConsoleApp != "" {
			consoles[a.ConsoleApp] = a.ID
			vc.Apps = append(vc.Apps, a.ConsoleApp)
		}
	}
	consoleVerifier, err := ward.NewVerifier(vc)
	if err != nil {
		return nil, srv.UsageError(fmt.Errorf("auth: %w", err))
	}
	auth := rpc.Auth{Enrollments: rpc.Enrollments{Issuer: cfg.Auth.Issuer, Pending: make(map[string]bool), Store: catalog}, Apps: cfg.AppIDs(), Verifier: verifier, ConsoleVerifier: consoleVerifier, Bridge: bridgeVerifier, ConsoleRoles: make(map[string]rpc.ConsoleRoles), Consoles: consoles, Hosted: hostedConsole(pool, cfg.Hosted)}
	for _, a := range cfg.Apps {
		auth.ConsoleRoles[a.ID] = rpc.ConsoleRoles{Admin: a.ConsoleAdminRole, Operator: a.ConsoleOperatorRole, EnrollmentRole: a.EnrollmentRole, EnrollmentTargets: a.EnrollmentTargets}
		if a.RequiresEnrollment {
			auth.Enrollments.Pending[a.ID] = true
		}
	}
	if keys := cfg.Keys(); len(keys) > 0 {
		auth.Keys, err = seal.NewAPIKeyVerifier(seal.APIKeyConfig{Prefix: rpc.KeyPrefix, Bearer: true, CacheTTL: -1, Store: seal.StaticAPIKeys(keys...)})
		if err != nil {
			return nil, err
		}
	}
	if w := cfg.Ward; w != nil {
		secretKeys := map[string]string{}
		for _, a := range cfg.Apps {
			secretKeys[a.ID] = a.SecretKey
		}
		client, err := ward.Dial(ward.ClientConfig{Address: w.Address, SecretKeys: secretKeys, Insecure: w.Insecure})
		if err != nil {
			return nil, fmt.Errorf("ward: %w", err)
		}
		onClose(func(context.Context) error { return client.Close() })
		owners, err := machines.New(client, w.CacheTTL)
		if err != nil {
			return nil, err
		}
		auth.Owners = owners
	}

	life := cfg.Lifecycle
	life.Logger = logger
	app, err := srv.New(life)
	if err != nil {
		return nil, srv.UsageError(fmt.Errorf("lifecycle: %w", err))
	}
	app.Check("postgres", db.Ping)
	addrs := map[string]func() net.Addr{}

	cellAddr := cfg.Hosted.Isle.CellAddr
	if tickets != nil && cellAddr != "" {
		cells := srv.HTTP(cellAddr, &http.Server{
			Handler:           tickets.Handler("/cell"),
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: time.Minute,
		})
		addrs["cell"] = cells.Addr
		app.Add(srv.Serve("cell", cells))
	}
	if !cfg.Internal.Disabled {
		routes := map[string]http.Handler{"GET /metrics": ins.PrometheusHandler()}
		if tickets != nil && cellAddr == "" {
			routes["/cell/"] = tickets.Handler("/cell")
		}
		internal := app.InternalServer(cfg.Internal.Addr, routes)
		addrs["internal"] = internal.Addr
		app.Add(srv.Serve("internal", internal))
	}

	handlers := map[string]http.Handler{"GET /oauth/callback": mcp.Callback{Plugins: service}}
	maps.Copy(handlers, (mcp.Handler{Plugins: service, Verifier: verifier, Apps: cfg.AppIDs(), Caller: auth.CallerOf, Logger: logger}).Routes())
	server := rest.NewServer(rest.ServerOptions{
		GRPCAddr: cfg.GRPC.Addr, HTTPAddr: cfg.HTTP.Addr, Logger: logger,
		// A decided approval runs its tool within the call.
		Deadline:        mw.DeadlineConfig{Default: 90 * time.Second, Max: 2 * time.Minute},
		Middleware:      rpc.Middleware(auth, logger),
		Gateway:         gatewayOptions(),
		WrapGateway:     func(h http.Handler) http.Handler { return pages.CORS(limitGatewayBody(auth.Console(h))) },
		Handlers:        handlers,
		Ready:           app.ReadyHandler(),
		Instrumentation: oteltrans.Instrumentation(ins),
		TrustedProxies:  cfg.HTTP.TrustedProxies,
	})
	if err := errors.Join(
		pluginv1.RegisterPluginServiceTrans(server.Gateway(), &rpc.PluginServer{Plugins: service, Auth: auth}),
		pluginv1.RegisterPublisherServiceTrans(server.Gateway(), &rpc.PublisherServer{Plugins: service, Auth: auth}),
		pluginv1.RegisterBridgeServiceTrans(server.Gateway(), &rpc.BridgeServer{Plugins: service, Auth: auth}),
		pluginv1.RegisterAdminServiceTrans(server.Gateway(), &rpc.AdminServer{Plugins: service, Auth: auth, Audit: auditLog}),
	); err != nil {
		return nil, err
	}
	addrs["http"], addrs["grpc"] = server.HTTPAddr, server.GRPCAddr

	var ancestors []string
	for _, a := range cfg.Apps {
		ancestors = append(ancestors, a.FrameAncestors...)
	}
	pageServer := srv.HTTP(cfg.Pages.Addr, &http.Server{
		Handler:           pages.Handler{Files: service, Origin: pagesURL, API: public, FrameAncestors: ancestors},
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
	})
	addrs["pages"] = pageServer.Addr

	jobs := &tick.Scheduler{}
	jobs.Add(
		tick.Job{Name: "sync", Schedule: tick.Every(cfg.Market.SyncEvery), Timeout: 10 * time.Minute, Run: service.SyncAll},
		tick.Job{Name: "call-limits", Schedule: tick.Every(time.Minute), Timeout: time.Minute, Run: limiter.Prune},
		tick.Job{Name: "approvals", Schedule: tick.Every(time.Minute), Timeout: time.Minute, Run: func(ctx context.Context) error {
			_, err := service.ExpireApprovals(ctx)
			return err
		}},
		tick.Job{Name: "approval-history", Schedule: tick.Every(time.Hour), Timeout: 10 * time.Minute, Run: func(ctx context.Context) error {
			_, err := service.PruneApprovals(ctx)
			return err
		}},
	)
	if tickets != nil {
		jobs.Add(tick.Job{Name: "cell-tickets", Schedule: tick.Every(time.Minute), Run: tickets.Prune})
	}
	if pool != nil {
		jobs.Add(tick.Job{Name: "cells", Schedule: tick.Every(time.Minute), Run: pool.Sweep})
	}

	app.Add(
		srv.Hook("migrations", func(ctx context.Context) error { return migrate(ctx, db, queue, auditStore) }, nil),
		srv.Serve("webhooks", dispatcher),
		srv.Serve("jobs", jobs),
		srv.Serve("pages", pageServer),
		srv.Serve("server", server),
		srv.Hook("started", func(context.Context) error {
			bound := map[string]net.Addr{}
			for name, addr := range addrs {
				if a := addr(); a != nil {
					bound[name] = a
					logger.Info("listening", slog.String("listener", name), slog.String("address", a.String()))
				}
			}
			logger.Info("serving", slog.Any("apps", cfg.AppIDs()), slog.String("hosted", cfg.Hosted.Runtime))
			if o.Started != nil {
				o.Started(bound)
			}
			return nil
		}, nil),
	)
	return app, nil
}

// The REST limit applies to the encoded JSON. A 20 MiB package needs
// 26.67 MiB of Base64 plus metadata. Import checks the decoded size too.
func gatewayOptions() rest.Options {
	return rest.Options{ForwardHeaders: ward.GatewayHeaders, AllowCrossOrigin: true, MaxRequestBytes: 27 << 20}
}

// Keep the gateway's usual 4 MiB limit everywhere except the console's
// operator-only package upload and the submissions of content plugins, whose
// 4 MiB take 5.33 MiB of Base64. Match before Console rewrites the path.
func limitGatewayBody(next http.Handler) http.Handler {
	const ordinary, submission = 4 << 20, 6 << 20
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(ordinary)
		if r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/v1/console/plugins:import":
				next.ServeHTTP(w, r)
				return
			case "/v1/publisher/submissions", "/v1/publisher/submissions:check", "/v1/console/app/official", "/v1/admin/app/official":
				limit = submission
			}
		}
		if r.ContentLength > limit {
			trans.WriteError(w, r, &http.MaxBytesError{Limit: limit})
			return
		}
		http.MaxBytesHandler(next, limit).ServeHTTP(w, r)
	})
}

// migrate brings the schema up to date: berth's tables, the webhook queue's
// and the audit trail's.
func migrate(ctx context.Context, db *cask.DB, queue *hail.Queue, audit *wake.SQL) error {
	if err := migrations.Apply(ctx, db); err != nil {
		return err
	}
	if err := queue.CreateTables(ctx); err != nil {
		return err
	}
	return audit.CreateTables(ctx)
}

// hostedRuntime returns the pool of hosted cells, and the tickets of isle
// cells' jobs, or nil when hosted plugins are off.
func hostedRuntime(cfg Config, logger *slog.Logger, db *cask.DB, keys *safe.Keyring) (*hosted.Pool, *hosted.Tickets, error) {
	h := cfg.Hosted
	pc := hosted.PoolConfig{MaxCells: h.MaxCells, Idle: h.Idle, Logger: logger, Runtime: h.Runtime}
	switch h.Runtime {
	case "process":
		logger.Warn("berth: hosted plugins run as local processes, without a sandbox")
		pc.Isolation, pc.Network = "process", "host"
		return hosted.NewPool(hosted.NewProcesses(hosted.ProcessConfig{Bun: h.Bun, Dir: h.Dir, Logger: logger}), pc), nil, nil
	case "isle":
		pc.Isolation, pc.Network = "isle", h.Isle.Network
		provider, err := opensandbox.New(h.Isle.Origin, h.Isle.APIKey, "berth")
		if err != nil {
			return nil, nil, fmt.Errorf("hosted: %w", err)
		}
		var tickets *hosted.Tickets
		if h.Isle.usesTickets() {
			tickets = hosted.NewSharedTickets(db.Pool(), keys)
		}
		launcher, err := hosted.NewIsle(hosted.IsleConfig{
			Shared: hosted.NewSharedCells(db.Pool(), pc), Provider: provider, Executor: hosted.Commands{Provider: provider}, Template: h.Isle.Template, Image: h.Isle.Image,
			CPU: h.Isle.CPU, MemoryMiB: h.Isle.MemoryMiB, Network: h.Isle.Network, CellURL: h.Isle.CellURL,
			Tickets: tickets, Logger: logger,
		})
		if err != nil {
			return nil, nil, srv.UsageError(err)
		}
		return hosted.NewPool(launcher, pc), tickets, nil
	}
	return nil, nil, nil
}

func hostedConsole(pool *hosted.Pool, cfg Hosted) *rpc.HostedConsole {
	return &rpc.HostedConsole{
		Status: func(ctx context.Context) (any, error) {
			if pool != nil {
				return pool.Status(ctx)
			}
			return hosted.Status{Mode: cfg.Runtime, Isolation: "none", Network: "none", MaxCells: cfg.MaxCells, IdleSeconds: int64(cfg.Idle / time.Second)}, nil
		},
		Reap: func(ctx context.Context) (any, error) {
			if pool == nil {
				return hosted.ReapResult{}, nil
			}
			return pool.ReapStatus(ctx)
		},
	}
}

// appEndpoints returns the enabled webhooks of the apps' backends by app
// ID. Only they are sent to.
func appEndpoints(cfg Config) map[string]webhooks.AppEndpoint {
	out := map[string]webhooks.AppEndpoint{}
	for _, a := range cfg.Apps {
		if !a.Webhook.Enabled {
			continue
		}
		ep := webhooks.AppEndpoint{URL: a.Webhook.URL}
		for _, s := range a.Webhook.Secrets {
			if secret, err := hail.ParseSecret(s); err == nil {
				ep.Secrets = append(ep.Secrets, secret)
			}
		}
		out[a.ID] = ep
	}
	return out
}
