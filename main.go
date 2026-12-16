package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/handler"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load("config.yaml")
	if err != nil {
		log.Fatal(err)
	}
	repo, err := repository.Open(cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer repo.Close()

	proxyService := service.NewProxyService(cfg)
	proxyPoolService := service.NewProxyPoolService(repo, proxyService, cfg)
	logService := service.NewLogService(repo)
	accountService := service.NewAccountService(repo, proxyService)
	accountService.SetLogger(logService)
	credentialImportService := service.NewCredentialImportService(repo, accountService, proxyPoolService, logService, cfg)
	accountService.SetReloginHook(credentialImportService.AutoReloginToken)
	upscaleService := service.NewUpscaleService(cfg, proxyService)
	contentFilter := service.NewContentFilter(cfg, proxyService)
	imageService := service.NewImageService(repo, cfg)
	imageService.SetUpscaler(upscaleService)
	galleryService := service.NewGalleryService(repo, imageService, contentFilter, cfg)
	imageService.SetGalleryHooks(galleryService.DeleteByImagePath, galleryService.AllImagePaths)
	conversationService := service.NewConversationService(repo)
	catalogService := service.NewCatalogService(accountService, proxyService, cfg)
	aiService := service.NewAIService(accountService, catalogService, imageService, logService, proxyService, cfg)
	aiService.SetUpscaler(upscaleService)
	aiService.SetContentFilter(contentFilter)
	audioService := service.NewAudioService(accountService, logService, proxyService, cfg)
	authService := service.NewAuthService(repo, cfg.APIKey)
	taskService := service.NewTaskService(repo, aiService, cfg)
	taskService.SetAuth(authService)
	cdkService := service.NewCDKService(repo, authService)
	backupService := service.NewBackupService(repo, cfg)
	registerService := service.NewRegisterService(repo, accountService, proxyService, logService)

	authHandler := handler.NewAuthHandler(authService, cfg.Version)
	systemHandler := handler.NewSystemHandler(cfg, proxyService)
	systemHandler.SetUpscaler(upscaleService)
	systemHandler.SetCatalog(catalogService)
	imageHandler := handler.NewImageHandler(imageService)
	taskHandler := handler.NewTaskHandler(taskService)
	galleryHandler := handler.NewGalleryHandler(galleryService)
	cdkHandler := handler.NewCDKHandler(cdkService)
	backupHandler := handler.NewBackupHandler(backupService)
	videoHandler := handler.NewVideoHandler()
	registerHandler := handler.NewRegisterHandler(registerService, authService)
	aiHandler := handler.NewAIHandler(aiService, logService)
	aiHandler.SetAuth(authService)

	engine := gin.New()
	engine.Use(gin.Recovery(), handler.CORS, handler.LimitBody(cfg))
	authHandler.RegisterLogin(engine)
	systemHandler.RegisterVersion(engine)
	imageHandler.RegisterPublic(engine)
	cdkHandler.RegisterPublic(engine)
	videoHandler.RegisterPublic(engine)
	registerHandler.RegisterSSE(engine)

	identity := handler.Identity(authService)
	api := engine.Group("/api", identity)
	authHandler.RegisterUserRoutes(api)
	handler.NewConversationHandler(conversationService).RegisterRoutes(api)
	taskHandler.RegisterRoutes(api)
	imageHandler.RegisterUserRoutes(api)
	galleryHandler.RegisterUserRoutes(api)
	videoHandler.RegisterUserRoutes(api)

	admin := engine.Group("/api", identity, handler.Admin)
	accountHandler := handler.NewAccountHandler(accountService)
	accountHandler.SetProxyPool(proxyPoolService)
	accountHandler.RegisterRoutes(admin)
	handler.NewProxyPoolHandler(proxyPoolService).RegisterRoutes(admin)
	handler.NewCredentialImportHandler(credentialImportService).RegisterRoutes(admin)
	authHandler.RegisterRoutes(admin)
	systemHandler.RegisterRoutes(admin)
	handler.NewOAuthHandler(service.NewOAuthService(proxyService), accountService).RegisterRoutes(admin)
	handler.NewSourceHandler(service.NewSourceService(repo, accountService, proxyService)).RegisterRoutes(admin)
	imageHandler.RegisterRoutes(admin)
	galleryHandler.RegisterAdminRoutes(admin)
	cdkHandler.RegisterRoutes(admin)
	backupHandler.RegisterRoutes(admin)
	registerHandler.RegisterRoutes(admin)
	handler.NewLogHandler(logService).RegisterRoutes(admin)
	handler.NewOverviewHandler(service.NewOverviewService(repo)).RegisterRoutes(admin)

	v1 := engine.Group("/v1", identity)
	handler.NewCatalogHandler(catalogService, cfg).RegisterRoutes(v1)
	aiHandler.RegisterRoutes(v1)
	handler.NewAudioHandler(audioService, logService).RegisterRoutes(v1)
	engine.NoRoute(handler.Static("web"))

	repo.FailRunningTasks(context.Background(), time.Now().UTC())
	repo.ResetAccountImageInflight(context.Background())

	scheduler := service.NewScheduler(accountService, imageService, taskService, logService, cfg)
	scheduler.SetProxyPool(proxyPoolService)
	scheduler.Run(ctx)
	backupService.StartScheduler(ctx)
	catalogService.StartScheduler(ctx)

	server := &http.Server{
		Addr:              net.JoinHostPort(cfg.Bind, cfg.Port),
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
		logService.Close()
		authService.Close()
	}()
	if err = server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	logService.Close()
	authService.Close()
}
