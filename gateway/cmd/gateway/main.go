package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"freewhatsapp/gateway"
	"freewhatsapp/gateway/api"
	"freewhatsapp/gateway/conns"
	"freewhatsapp/gateway/events"
	"freewhatsapp/gateway/hub"
	"freewhatsapp/gateway/installer"
	"freewhatsapp/gateway/media"
	"freewhatsapp/gateway/panel"
	"freewhatsapp/gateway/router"
	"freewhatsapp/gateway/store"
	"freewhatsapp/gateway/webhook"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gateway serve | create-account --name N --email E --password P [--webhook URL] [--superadmin]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "create-account":
		err = createAccount(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func createAccount(args []string) error {
	fs := flag.NewFlagSet("create-account", flag.ExitOnError)
	name := fs.String("name", "", "account name")
	email := fs.String("email", "", "user email")
	password := fs.String("password", "", "user password")
	webhookURL := fs.String("webhook", "", "webhook URL")
	super := fs.Bool("superadmin", false, "make the user a superadmin")
	fs.Parse(args)
	if *name == "" || *email == "" || *password == "" {
		return fmt.Errorf("--name, --email and --password are required")
	}
	dsn := os.Getenv("FW_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("FW_DATABASE_URL is required")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	acc, key, err := st.CreateAccount(ctx, *name, *webhookURL)
	if err != nil {
		return err
	}
	if _, err := st.CreateUser(ctx, acc.ID, *email, *password, *super); err != nil {
		return err
	}
	fmt.Printf("account_id: %s\napi_key: %s\nwebhook_secret: %s\n", acc.ID, key, acc.WebhookSecret)
	return nil
}

func serve() error {
	cfg, err := gateway.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer st.Close()
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	defer rdb.Close()
	redisOpt := asynq.RedisClientOpt{Addr: cfg.RedisAddr}
	aclient := asynq.NewClient(redisOpt)
	defer aclient.Close()
	signer, err := media.New(ctx, cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3Bucket, cfg.S3SSL)
	if err != nil {
		return fmt.Errorf("media: %w", err)
	}

	rt := router.New(rdb, cfg.InstanceID)
	proc := events.New(st, webhook.NewEnqueuer(aclient), signer, rt.IsOnline, aclient)
	h := hub.New(st, proc, rt)
	rt.SetLocal(h)
	routerCtx, cancelRouter := context.WithCancel(ctx)
	defer cancelRouter()
	go func() {
		if err := rt.Run(routerCtx); err != nil && routerCtx.Err() == nil {
			log.Printf("router: %v", err)
		}
	}()

	svc := &conns.Service{Store: st, Router: rt, Notify: proc, PublicURL: cfg.PublicURL}
	inst := installer.New(st, cfg.ReleasesDir, cfg.PublicURL)
	mux := http.NewServeMux()
	mux.Handle("/agent/ws", h)
	mux.Handle("/agent/enroll", hub.EnrollHandler(st))
	mux.Handle("/v1/", api.New(st, svc, rt))
	mux.Handle("/i/", inst)
	mux.Handle("/updates/", inst)
	mux.Handle("/", panel.New(st, svc, cfg.SessionSecret, cfg.PublicURL))

	wmux := asynq.NewServeMux()
	wmux.Handle(webhook.TaskDeliver, webhook.NewHandler(st, &http.Client{Timeout: 15 * time.Second}))
	wmux.Handle(events.TaskOfflineCheck, proc.OfflineCheckHandler())
	asrv := asynq.NewServer(redisOpt, asynq.Config{
		Concurrency: 10,
		Queues:      map[string]int{"default": 1},
		RetryDelayFunc: func(n int, e error, t *asynq.Task) time.Duration {
			return webhook.RetryDelay(n, e, t)
		},
	})
	if err := asrv.Start(wmux); err != nil {
		return fmt.Errorf("asynq: %w", err)
	}

	go func() {
		for t := time.NewTicker(time.Hour); ; {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := st.PruneProcessedEvents(ctx, 7*24*time.Hour); err != nil {
					log.Printf("prune processed_events: %v", err)
				}
			}
		}
	}()

	srv := &http.Server{Addr: cfg.Addr, Handler: mux}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("gateway %s listening on %s", cfg.InstanceID, cfg.Addr)

	select {
	case err = <-errc:
	case <-ctx.Done():
		err = nil
	}
	sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	if e := srv.Shutdown(sctx); e != nil && err == nil {
		err = e
	}
	asrv.Shutdown()
	cancelRouter()
	return err
}
