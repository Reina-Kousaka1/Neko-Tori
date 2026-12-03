package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/bot"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/controller"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/gaming"
)

func main() {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		slog.Error("Neko-Tori configuration is invalid")
		os.Exit(2)
	}
	db, err := database.New(cfg)
	if err != nil {
		slog.Error("NekoDB client initialization failed")
		os.Exit(2)
	}
	defer db.Close()
	capabilityCtx, cancelCapabilities := context.WithTimeout(context.Background(), cfg.DatabaseTimeout)
	missingCapabilities, capabilityErr := db.VerifyRequiredOperations(capabilityCtx)
	cancelCapabilities()
	switch {
	case capabilityErr != nil:
		slog.Warn("NekoDB capability discovery is unavailable; continuing with normal readiness checks")
	case len(missingCapabilities) != 0:
		slog.Warn("NekoDB principal is missing adapter operation grants", "operations", strings.Join(missingCapabilities, ","))
	default:
		slog.Info("NekoDB principal grants satisfy the Neko-Tori adapter contract")
	}
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		slog.Error("command registry initialization failed")
		os.Exit(2)
	}
	if err := gaming.RegisterCommands(registry, gaming.New(cfg.FortniteAPIKey, cfg.OsuClientID, cfg.OsuClientSecret, cfg.ArenyzeAPIKey)); err != nil {
		slog.Error("gaming command initialization failed")
		os.Exit(2)
	}
	runtime, err := bot.New(cfg, registry)
	if err != nil {
		slog.Error("Discord runtime initialization failed")
		os.Exit(2)
	}
	if err := runtime.SetDatabaseReadiness(db); err != nil {
		slog.Error("NekoDB readiness initialization failed")
		os.Exit(2)
	}
	if err := runtime.RegisterAutoMod(db); err != nil {
		slog.Error("AutoMod initialization failed")
		os.Exit(2)
	}
	runtime.SetPresenceCalendar(db)
	runtime.SetPresenceNailStudio(db)
	if err := runtime.RegisterModerationCommands(db); err != nil {
		slog.Error("moderation command initialization failed")
		os.Exit(2)
	}
	if err := runtime.RegisterModmail(db); err != nil {
		slog.Error("Modmail command initialization failed")
		os.Exit(2)
	}
	if cfg.SuggestionChannelID != "" {
		if err := runtime.RegisterSuggestionOutbox(db); err != nil {
			slog.Error("durable suggestion delivery initialization failed")
			os.Exit(2)
		}
	}
	if err := runtime.RegisterReminders(db); err != nil {
		slog.Error("reminder command initialization failed")
		os.Exit(2)
	}
	run := runtime.Run
	if cfg.NCAddress != "" {
		client, e := controller.New(controller.Config{Address: cfg.NCAddress, ServerName: cfg.NCServerName, CAFile: cfg.NCCAFile, CertificateFile: cfg.NCCertFile, PrivateKeyFile: cfg.NCKeyFile, Version: "1.0.0", HeartbeatInterval: cfg.NCHeartbeatInterval, Health: runtime.ControllerHealth})
		if e != nil {
			slog.Error("Neko Controller client configuration is invalid")
			os.Exit(2)
		}
		run = func(ctx context.Context) error {
			clientCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- client.Run(clientCtx) }()
			runErr := runtime.Run(ctx)
			cancel()
			return errors.Join(runErr, <-done)
		}
	}
	if err := bot.RunFromEnvironmentWithReload(run, db.ReloadTLS); err != nil {
		slog.Error("Neko-Tori runtime stopped with an error", "cause", err.Error())
		os.Exit(1)
	}
}
