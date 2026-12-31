// hsa-api: the HSA receipt tracker's API server and admin commands.
//
//	hsa-api [serve]                 run the API (applies migrations first)
//	hsa-api migrate                 apply migrations and exit
//	hsa-api pg-to-sqlite --pg-url … one-off copy from the old Postgres database
//	hsa-api create-admin --username alice --display-name "Alice"
//	                                first admin; claims receipts migrated from Postgres
//	hsa-api new-master-key          print a key for HSA_MASTER_KEYS
//	hsa-api reencrypt               re-seal saved API keys with the newest master key
//	hsa-api export-labels --out DIR training data: readings, labels and images
//	hsa-api snapshot                copy the database to <receipts>/_db now, while the
//	                                app runs; BACKUP_TAG=pre-v1.2.0 names it
//	hsa-api version                 print the version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"hsa-app/internal/ai"
	"hsa-app/internal/api"
	"hsa-app/internal/audit"
	"hsa-app/internal/auth"
	"hsa-app/internal/backup"
	"hsa-app/internal/crypto"
	"hsa-app/internal/db"
	"hsa-app/internal/demo"
	"hsa-app/internal/files"
	"hsa-app/internal/jobs"
	"hsa-app/internal/ocr"
	"hsa-app/internal/pgcopy"
	"hsa-app/internal/refine"
	"hsa-app/internal/store"
	"hsa-app/internal/updater"
	"hsa-app/internal/users"
)

// version is set when a release is built (-ldflags "-X main.version=v1.2.3").
var version = "dev"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(log)
	case "migrate":
		err = migrate(log)
	case "pg-to-sqlite":
		err = pgToSQLite(args)
	case "create-admin":
		err = createAdmin(args)
	case "snapshot":
		err = snapshot(log)
	case "version":
		fmt.Println(version)
	case "new-master-key":
		fmt.Println(crypto.NewKey())
	case "reencrypt":
		err = reencrypt()
	case "export-labels":
		err = exportLabels(args)
	default:
		err = fmt.Errorf("unknown command %q (serve, migrate, pg-to-sqlite, create-admin, new-master-key, reencrypt, export-labels, snapshot, version)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func dbPath() string { return env("DB_PATH", "/var/lib/hsa/hsa.db") }

func migrate(log *slog.Logger) error {
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	applied, err := db.Migrate(context.Background(), conn)
	for _, m := range applied {
		log.Info("migration applied", "migration", m)
	}
	return err
}

func serve(log *slog.Logger) error {
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	applied, err := db.Migrate(context.Background(), conn)
	for _, m := range applied {
		log.Info("migration applied", "migration", m)
	}
	if err != nil {
		return err
	}
	if newer, err := db.Newer(context.Background(), conn); err != nil {
		return err
	} else if newer {
		log.Warn("a newer version has changed this database; running on it as it is", "version", version)
	}
	fs := files.Store{Root: env("HSA_DIR", "/data/hsa")}
	if err := fs.Ensure(); err != nil {
		return fmt.Errorf("receipt directory: %w", err)
	}
	hops, _ := strconv.Atoi(env("FORWARDED_HOPS", "0"))
	keys, err := crypto.Parse(os.Getenv("HSA_MASTER_KEYS"))
	if err != nil {
		return fmt.Errorf("HSA_MASTER_KEYS: %w", err)
	}
	if !keys.Configured() {
		log.Warn("no HSA_MASTER_KEYS: AI provider keys can't be saved in the app")
	}
	aiStore := &ai.Store{DB: conn, Keys: keys}
	worker := ocr.NewClient(env("OCR_SERVICE_URL", "http://localhost:8001"))
	var reader interface {
		Read(ctx context.Context, who ocr.Who, route, tier, filename string, data []byte) (*ocr.Reading, error)
	} = &ocr.Runner{AI: aiStore, Worker: worker}
	isDemo := env("HSA_DEMO", "false") == "true"
	if isDemo {
		// Canned readings at no cost: the demo never calls a model.
		reader = demo.NewReader(aiStore)
	}
	refiner := &refine.Refiner{Store: store.Store{DB: conn}, Files: fs, Reader: reader}
	deadline, _ := strconv.Atoi(env("REFINE_DEADLINE_HOURS", "48"))
	queue := &jobs.Queue{DB: conn, Log: log, DeadlineAfter: time.Duration(deadline) * time.Hour,
		DefaultSchedule: jobs.Schedule{Window: env("REFINE_WINDOW", "01:00-06:00"), Timezone: env("TIMEZONE", "UTC")},
		Handlers: map[string]jobs.Handler{
			refine.Kind: refiner.Handle,
		}}
	if p := queue.DefaultSchedule.Validate(); p != "" {
		return fmt.Errorf("REFINE_WINDOW / TIMEZONE: %s", p)
	}
	srv := &api.Server{
		Store: store.Store{DB: conn},
		Users: users.Store{DB: conn},
		Sessions: &auth.Sessions{DB: conn, IdleTTL: 14 * 24 * time.Hour, AbsoluteTTL: 30 * 24 * time.Hour,
			Secure: env("COOKIE_SECURE", "true") != "false"},
		Audit:         audit.Log{DB: conn},
		Files:         fs,
		AI:            aiStore,
		Reader:        reader,
		Worker:        worker,
		Jobs:          queue,
		Log:           log,
		ForwardedHops: hops,
		LoginByIP:     &auth.Window{Limit: 20, Span: 15 * time.Minute},
		LoginByUser:   &auth.Window{Limit: 5, Span: 15 * time.Minute},
		Demo:          isDemo,
		DemoAccounts:  demo.Accounts,
		DemoAll:       &auth.Window{Limit: 300, Span: time.Minute},
		DemoWrites:    &auth.Window{Limit: 40, Span: time.Minute},
	}
	if !isDemo { // the demo runs without a worker
		srv.Previews = worker
	}
	srv.Updates = &updater.Service{Version: version, Command: os.Getenv("HSA_UPDATE_COMMAND"), BacksUp: true,
		Releases: "https://github.com/shane-lockhoof07/hsa_tracker_app/releases",
		Guide:    "https://github.com/shane-lockhoof07/hsa_tracker_app#update"}
	if u, t := os.Getenv("HSA_UPDATER_URL"), os.Getenv("HSA_UPDATER_TOKEN"); u != "" && t != "" && !isDemo {
		srv.Updates.Client = updater.New(u, t)
	}
	httpSrv := &http.Server{
		Addr:              ":" + env("PORT", "8080"),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if isDemo {
		world := demo.World{DB: conn, Files: fs,
			Upload: func(ctx context.Context, accountID int64, userID string, s demo.Sample) (store.Receipt, error) {
				return srv.AddReceipt(ctx, accountID, userID, "receipt.png", s.Image())
			},
			Refine: func(ctx context.Context, receiptID int64, userID string) error {
				var jobID int64
				conn.QueryRowContext(ctx, `SELECT id FROM jobs WHERE status = 'pending' AND payload LIKE ?`,
					fmt.Sprintf(`%%"receipt_id":%d}%%`, receiptID)).Scan(&jobID)
				payload, _ := json.Marshal(refine.Payload{ReceiptID: receiptID})
				return refiner.Handle(ctx, jobs.Job{ID: jobID, Kind: refine.Kind, Payload: payload, UserID: userID})
			}}
		if err := world.Reset(ctx); err != nil {
			return fmt.Errorf("demo reset: %w", err)
		}
		log.Info("demo: world built")
		go func() {
			for {
				now := time.Now().UTC()
				next := time.Date(now.Year(), now.Month(), now.Day(), 4, 0, 0, 0, time.UTC)
				if !next.After(now) {
					next = next.Add(24 * time.Hour)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(next)):
					if err := world.Reset(ctx); err != nil {
						log.Error("demo: nightly reset failed", "err", err)
					}
				}
			}
		}()
	}
	if env("JOBS_ENABLED", "true") != "false" {
		go queue.Work(ctx)
	}
	if env("SNAPSHOTS_ENABLED", "true") != "false" && !isDemo {
		// Before the 02:30 offsite sync, in the deployment's time zone.
		snaps := &backup.Snapshots{DB: conn, Dir: filepath.Join(fs.Root, "_db"), Loc: location(), Hour: 2, Log: log}
		go snaps.Run(ctx)
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		httpSrv.Shutdown(shutdown)
	}()
	log.Info("listening", "version", version, "addr", httpSrv.Addr, "db", dbPath(), "receipts", fs.Root)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func location() *time.Location {
	loc, err := time.LoadLocation(env("TIMEZONE", "UTC"))
	if err != nil {
		return time.UTC
	}
	return loc
}

// snapshot copies the database now. It never migrates: before an update it
// must save what is there.
func snapshot(log *slog.Logger) error {
	// Opening a database that isn't there would make an empty one.
	if _, err := os.Stat(dbPath()); err != nil {
		return err
	}
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	if v, err := db.Version(ctx, conn); err != nil || v == 0 {
		return fmt.Errorf("%s holds no database to copy (%v)", dbPath(), err)
	}
	s := &backup.Snapshots{DB: conn, Dir: filepath.Join(env("HSA_DIR", "/data/hsa"), "_db"), Loc: location(), Tag: os.Getenv("BACKUP_TAG")}
	path, err := s.Take(ctx)
	if err != nil {
		return err
	}
	log.Info("snapshot written", "path", path)
	return nil
}

func pgToSQLite(args []string) error {
	f := flag.NewFlagSet("pg-to-sqlite", flag.ExitOnError)
	pgURL := f.String("pg-url", os.Getenv("PG_URL"), "Postgres URL of the old database (read only)")
	out := f.String("sqlite", dbPath(), "SQLite file to create")
	receipts := f.String("receipts", env("HSA_DIR", "/data/hsa"), "receipt root, to check files (empty = skip)")
	force := f.Bool("force", false, "replace an existing SQLite file from a previous trial run")
	f.Parse(args)
	if *pgURL == "" {
		return errors.New("--pg-url (or PG_URL) is required")
	}
	return pgcopy.Run(context.Background(), pgcopy.Options{
		PGURL: *pgURL, SQLitePath: *out, ReceiptsDir: *receipts, Force: *force,
	})
}

// createAdmin makes the first admin, or claims the placeholder admin that
// owns the receipts migrated from Postgres. The password comes from a prompt,
// or HSA_ADMIN_PASSWORD for scripted setups.
func createAdmin(args []string) error {
	f := flag.NewFlagSet("create-admin", flag.ExitOnError)
	username := f.String("username", "", "login name (2-32 of a-z 0-9 . _ -)")
	display := f.String("display-name", "", "name shown in the app")
	f.Parse(args)
	*username = strings.ToLower(strings.TrimSpace(*username))
	if !users.ValidUsername(*username) || strings.TrimSpace(*display) == "" {
		return errors.New("--username (2-32 of a-z 0-9 . _ -) and --display-name are required")
	}
	pw := os.Getenv("HSA_ADMIN_PASSWORD")
	if pw == "" {
		fmt.Fprint(os.Stderr, "Password: ")
		a, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return fmt.Errorf("reading the password needs a terminal (or set HSA_ADMIN_PASSWORD): %w", err)
		}
		fmt.Fprint(os.Stderr, "Repeat password: ")
		b, _ := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if string(a) != string(b) {
			return errors.New("the passwords don't match")
		}
		pw = string(a)
	}
	hash, err := auth.Hash(context.Background(), pw)
	if err != nil {
		return err
	}
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	if _, err := db.Migrate(ctx, conn); err != nil {
		return err
	}
	us := users.Store{DB: conn}
	u, claimed, err := us.Claim(ctx, *username, strings.TrimSpace(*display), hash)
	if err != nil {
		return err
	}
	action := "user.created_admin"
	// On a fresh install the placeholder owns nothing; only say "claimed"
	// when there were receipts to claim.
	if accts, _ := us.Accounts(ctx, u.ID); claimed && len(accts) == 0 {
		claimed = false
	}
	if claimed {
		action = "user.bootstrap_admin"
		fmt.Printf("Claimed the existing receipts as admin %q.\n", u.Username)
	} else {
		fmt.Printf("Created admin %q.\n", u.Username)
	}
	return audit.Record(ctx, conn, "", action, "user", u.ID, "cli", map[string]any{"username": u.Username})
}

func reencrypt() error {
	keys, err := crypto.Parse(os.Getenv("HSA_MASTER_KEYS"))
	if err != nil || !keys.Configured() {
		return fmt.Errorf("HSA_MASTER_KEYS must be set: %v", err)
	}
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	if _, err := db.Migrate(ctx, conn); err != nil {
		return err
	}
	n, err := (&ai.Store{DB: conn, Keys: keys}).Reencrypt(ctx)
	fmt.Printf("Re-encrypted %d key(s) with master key %d.\n", n, keys.Current())
	if err == nil {
		err = audit.Record(ctx, conn, "", "crypto.reencrypted", "", "", "cli", map[string]any{"rows": n, "to_version": keys.Current()})
	}
	return err
}

// exportLabels writes the training set: one JSON line per receipt that has
// labels, with every reading and label, and a copy of its image.
func exportLabels(args []string) error {
	f := flag.NewFlagSet("export-labels", flag.ExitOnError)
	out := f.String("out", "", "directory to write into (must not exist)")
	f.Parse(args)
	if *out == "" {
		return errors.New("--out is required")
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists", *out)
	}
	conn, err := db.Open(dbPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	st := store.Store{DB: conn}
	fs := files.Store{Root: env("HSA_DIR", "/data/hsa")}
	labels, err := st.Labels(ctx, 0)
	if err != nil {
		return err
	}
	byReceipt := map[int64][]store.Label{}
	var order []int64
	for _, l := range labels {
		if _, seen := byReceipt[l.ReceiptID]; !seen {
			order = append(order, l.ReceiptID)
		}
		l.ByUser = "" // the dataset doesn't need who said it
		byReceipt[l.ReceiptID] = append(byReceipt[l.ReceiptID], l)
	}
	if err := os.MkdirAll(filepath.Join(*out, "images"), 0o750); err != nil {
		return err
	}
	lines, err := os.Create(filepath.Join(*out, "labels.jsonl"))
	if err != nil {
		return err
	}
	defer lines.Close()
	enc := json.NewEncoder(lines)
	for _, id := range order {
		rec, err := st.Get(ctx, id)
		if err != nil {
			continue
		}
		exts, _ := st.Extractions(ctx, id)
		image := ""
		if abs, err := fs.Resolve(rec.ImagePath); err == nil {
			if data, err := os.ReadFile(abs); err == nil {
				image = filepath.Join("images", fmt.Sprintf("%d%s", id, filepath.Ext(abs)))
				os.WriteFile(filepath.Join(*out, image), data, 0o640)
			}
		}
		enc.Encode(map[string]any{"receipt_id": id, "image": image, "final": map[string]any{
			"vendor": rec.Vendor, "date": rec.Date, "total": rec.Total.Dollars(), "status": rec.Status},
			"extractions": exts, "labels": byReceipt[id]})
	}
	fmt.Printf("Exported %d labelled receipts to %s\n", len(order), *out)
	return nil
}
