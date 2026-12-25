// qubership-nifi-git-service exposes HTTP endpoints for managing NiFi flows and branches in Git.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/config"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/controller"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/gitprovider"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/netcracker/qubership-core-lib-go-actuator-common/v2/health"
	fiberserver "github.com/netcracker/qubership-core-lib-go-fiber-server-utils/v2"
	"github.com/netcracker/qubership-core-lib-go-fiber-server-utils/v2/security"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/netcracker/qubership-core-lib-go/v3/context-propagation/baseproviders"
	"github.com/netcracker/qubership-core-lib-go/v3/context-propagation/ctxmanager"
	"github.com/netcracker/qubership-core-lib-go/v3/logging"
	_ "github.com/netcracker/qubership-core-lib-go/v3/memlimit"
	"github.com/netcracker/qubership-core-lib-go/v3/serviceloader"
)

// main logs service failures and exits with status 1.
func main() {
	configloader.InitWithSourcesArray(configloader.BasePropertySources())
	logger := logging.GetLogger("main")
	if err := run(); err != nil {
		logger.Error("%s", err.Error())
		os.Exit(1)
	}
}

// run serves requests until the listener fails or the process receives a shutdown signal.
func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app, err := newApp(ctx, cfg)
	if err != nil {
		return err
	}
	listen := make(chan error, 1)
	go func() { listen <- app.Listen(cfg.ListenAddr) }()
	select {
	case err := <-listen:
		return err
	case <-ctx.Done():
		return app.ShutdownWithTimeout(40 * time.Second)
	}
}

func newApp(shutdownCtx context.Context, cfg config.Settings) (*fiber.App, error) {
	ctxmanager.Register(baseproviders.Get())
	serviceloader.Register(1, &security.DummyFiberServerSecurityMiddleware{})
	healthService, err := health.NewHealthService()
	if err != nil {
		return nil, err
	}
	builder := fiberserver.New(fiber.Config{
		BodyLimit:    entity.MaxFlowSize,
		ErrorHandler: controller.NewAPIErrorHandler(cfg.BatchArchiveSize),
		ReadTimeout:  40 * time.Second,
		WriteTimeout: 40 * time.Second,
	}).WithHealth("/health", healthService)
	if cfg.MonitoringEnabled {
		builder.WithPrometheus("/prometheus")
	}
	app, err := builder.Process()
	if err != nil {
		return nil, err
	}
	app.Get("/ready", func(c *fiber.Ctx) error {
		if shutdownCtx.Err() != nil {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"status": health.StatusProblem})
		}
		return c.JSON(fiber.Map{"status": health.StatusUp})
	})

	var git, batchGit service.FlowGitProvider
	if cfg.Provider == "github" {
		client := gitprovider.NewGitHub(cfg.APIURL, cfg.GitToken)
		git, batchGit = client, client.WithoutResponseSizeLimit()
	} else {
		client := gitprovider.NewGitLab(cfg.APIURL, cfg.GitToken)
		git, batchGit = client, client.WithoutResponseSizeLimit()
	}
	controller.RegisterBranchRoutes(app, service.NewBranches(cfg.Provider, cfg.Repository, git), cfg.ServiceToken)
	flows := service.NewFlows(cfg.Provider, cfg.Repository, git)
	controller.RegisterFlowRoutes(app, flows, cfg.ServiceToken)
	batchFlows := service.NewFlows(cfg.Provider, cfg.Repository, batchGit)
	if err := controller.RegisterBatchRoutes(app, batchFlows, cfg.ServiceToken, cfg.BatchArchiveRoot, cfg.BatchArchiveSize); err != nil {
		return nil, err
	}
	return app, nil
}
