package main

import (
	"log/slog"
	"os"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/bot"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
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
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		slog.Error("command registry initialization failed")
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
	if err := runtime.RegisterModerationCommands(db); err != nil {
		slog.Error("moderation command initialization failed")
		os.Exit(2)
	}
	if err := runtime.RegisterModmail(db); err != nil {
		slog.Error("Modmail command initialization failed")
		os.Exit(2)
	}
	if err := bot.RunFromEnvironmentWithReload(runtime.Run, db.ReloadTLS); err != nil {
		slog.Error("Neko-Tori runtime stopped with an error")
		os.Exit(1)
	}
}
