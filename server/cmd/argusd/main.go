// Command argusd 是 Argus 控制面的唯一入口（05 §2.2）。
//
//	--role / AG_ROLE = api | controller | collector | all
//
// 装配顺序：config → logger → store(迁移) → notifier → seed → machines → registry
// → executor → orchestrator（线性管道推进器）→ report → api(+webui) → 优雅退出。
//
// 执行层：*executor.Executor 已对齐 ports.JobSpec / ports.JobHandle 冻结接口
// （S2 波次落地），本文件只按 ports.Executor / ports.ResultValidator 编程。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ucm-system/testplane/server/internal/api"
	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/executor"
	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/imagereg"
	"github.com/ucm-system/testplane/server/internal/k8s"
	"github.com/ucm-system/testplane/server/internal/modelprobe"
	"github.com/ucm-system/testplane/server/internal/observe"
	"github.com/ucm-system/testplane/server/internal/orchestrator"
	"github.com/ucm-system/testplane/server/internal/registry"
	"github.com/ucm-system/testplane/server/internal/report"
	"github.com/ucm-system/testplane/server/internal/runnerpod"
	"github.com/ucm-system/testplane/server/internal/store"
	"github.com/ucm-system/testplane/server/internal/webui"
)

// version 由 -ldflags "-X main.version=..." 注入。
var version = "0.1.0-dev"

func main() {
	if err := run(); err != nil {
		slog.Default().Error("启动失败", "err", err)
		os.Exit(1)
	}
}

func run() error {
	// 子命令/参数：`--role=...`、`--auth=dev`、`migrate up`（Helm pre-upgrade hook，06 §6.2）。
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "migrate" {
		return runMigrate(args[1:])
	}
	flags := parseFlags(args)

	cfg, err := config.Load()
	if err != nil {
		// migrate 之外的场景：配置非法直接退出（fail fast）。
		return err
	}
	if v, ok := flags["role"]; ok && v != "" {
		cfg.Role = config.Role(v)
		if !cfg.Role.Valid() {
			return fmt.Errorf("--role=%q 非法，允许 api|controller|collector|all", v)
		}
	}
	if v, ok := flags["auth"]; ok && v != "" {
		cfg.AuthMode = v
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("argusd 启动",
		"version", version, "role", cfg.Role, "addr", cfg.HTTPAddr,
		"storage_root", cfg.StorageRoot, "dsn", cfg.RedactedDSN(),
		"max_global_concurrency", cfg.MaxGlobalConcurrency,
		// 字节上限按解析后的值打出来（#296）：配了单位后生效值一眼可见。
		"result_max_bytes", cfg.ResultMaxBytes,
		"artifact_max_bytes", cfg.ArtifactMaxBytes,
		"log_segment_max_bytes", cfg.LogSegmentMaxBytes)
	if cfg.AuthMode != "dev" {
		// 信息级：打印生效的鉴权配置（不含 client secret / session key）。
		fields := []any{
			"auth_mode", cfg.AuthMode,
			"env", cfg.Env,
			"client_id", cfg.OIDCClientID,
			"redirect_url", cfg.OIDCRedirectURL,
		}
		if cfg.AuthMode == "oauth2" {
			fields = append(fields,
				"authorize_url", cfg.OAuth2AuthorizeURL,
				"token_url", cfg.OAuth2TokenURL,
				"userinfo_url", cfg.OAuth2UserinfoURL,
			)
		}
		logger.Info("鉴权配置生效", fields...)
	}

	// ---- store（含启动迁移）----
	st, err := store.New(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer st.Close()

	notifier := store.NewNotifier(st.Pool())
	st.SetNotifier(notifier)
	notifier.StartListener(ctx)

	if err := st.SeedDefaults(ctx); err != nil {
		logger.Warn("种子数据失败（继续启动）", "err", err)
	}
	st.SetClusterName(cfg.ClusterName)
	machines := store.NewMachines(st, notifier)

	// ---- Runner 注册表（启动扫描一次，K-3）----
	reg := registry.New(&registryStorage{reg: store.NewRunnerRegistry(st)}, registry.Options{
		Logf: func(format string, args ...any) { logger.Info(fmt.Sprintf(format, args...), "component", "registry") },
		// 部署侧镜像改写（内网仓库）：只改引用，不参与 Runner 内容指纹。
		ImagePrefixMap: cfg.RunnerImagePrefixMap,
		ImageOverrides: cfg.RunnerImageOverrides,
	})
	runnersDir := resolveRunnersDir(cfg.RunnersDir, logger)
	if _, err := reg.Load(ctx, runnersDir); err != nil {
		// K-3：注册表有错 → 拒绝启动（只有 controller 角色需要强校验）。
		if cfg.Role.RunsController() {
			return fmt.Errorf("Runner 注册表校验失败（%s）: %w", runnersDir, err)
		}
		logger.Warn("Runner 注册表校验失败，api 继续启动", "err", err, "dir", runnersDir)
	}
	logger.Info("Runner 注册表就绪", "dir", runnersDir, "count", reg.Len())

	// ---- 统一共享挂载（D-65）：表是运行时真源，env 只做首次启动的种子 ----
	if imported, err := st.SharedMounts.SeedIfEmpty(ctx, cfg.SharedMounts); err != nil {
		logger.Warn("统一共享挂载种子导入失败（继续启动，管理面仍可用）", "err", err)
	} else if imported > 0 {
		logger.Info("统一共享挂载种子已导入（AG_SHARED_MOUNTS → shared_mounts）", "imported", imported)
	} else if len(cfg.SharedMounts) > 0 {
		logger.Info("统一共享挂载已有管理面记录，跳过 env 种子（D-65：DB 是真源）")
	}
	// 渲染/提交校验的运行时来源：读 DB 里启用中的行。
	sharedMountsFn := sharedMountsFromStore(st)

	// ---- 统一共享挂载 preflight（D-63 ④ / D-65：缺失只告警，不拒绝启动、不阻断 Pod）----
	preflightSharedMounts(ctx, cfg, st, logger)

	// ---- 报告 ----
	reportWriter := &report.Writer{
		Store: st, Root: cfg.StorageRoot,
		MaxReportBytes: 20 << 20, Logger: logger,
	}
	// Task 落终态（事务提交后）异步生成 report.json / report.md / metadata.json / events.jsonl。
	st.SetTaskFinishedHook(func(ctx context.Context, taskID string) {
		path, err := reportWriter.WriteTaskReport(ctx, taskID)
		if err != nil {
			logger.Error("报告生成失败（不回滚终态）", "err", err, "task_id", taskID)
			return
		}
		if _, err := st.EmitTaskEvent(ctx, taskID, domain.EventReportWritten,
			map[string]any{"path": path}, "system:report"); err != nil {
			logger.Warn("写 report.written 事件失败", "err", err, "task_id", taskID)
		}
	})
	resultValidator := &report.Validator{MaxBytes: cfg.ResultMaxBytes}

	// ---- 编排器（线性管道推进器；执行器不可用时只跑 api）----
	var (
		scheduler *orchestrator.Scheduler
		runErr    chan error
	)
	if cfg.Role.RunsController() {
		sched, err := buildScheduler(ctx, cfg, st, machines, reg, resultValidator, logger)
		if err != nil {
			logger.Warn("controller 未启用（K8s/执行器不可用）", "err", err)
		} else {
			scheduler = sched
		}
	}
	if scheduler != nil {
		runErr = make(chan error, 2)
		go func() {
			logger.Info("orchestrator 循环启动",
				"concurrency", cfg.MaxGlobalConcurrency, "attempt_max", cfg.AttemptMax)
			runErr <- scheduler.Run(ctx)
		}()
	}

	// ---- Volcano 队列快照（E-11、C-4.8）----
	// 只读：轮询 queues + podgroups，15s TTL 缓存 + 单飞 + 失败退避 60s。
	// 构造失败就留 nil，/queue-status 的 volcano 块自动降级 scheduler_unavailable。
	var volcanoProvider api.VolcanoProvider
	if cfg.VolcanoEnabled {
		v, err := k8s.NewVolcano(k8s.Options{Kubeconfig: cfg.Kubeconfig}, k8s.VolcanoOptions{
			Enabled:    true,
			Cluster:    cfg.ClusterName,
			Namespaces: cfg.VolcanoNamespaces,
			TTL:        cfg.VolcanoTTL,
			Logger:     logger,
		})
		if err != nil {
			logger.Warn("Volcano 队列快照未接入（降级 scheduler_unavailable）", "err", err)
		} else {
			volcanoProvider = &volcanoBridge{v: v}
			logger.Info("Volcano 队列快照就绪",
				"cluster", cfg.ClusterName, "namespaces", cfg.VolcanoNamespaces,
				"ttl", cfg.VolcanoTTL)
		}
	} else {
		// 配置关闭 ≠ 集群没装：四态里的 disabled（不是 crd_missing，也不是"0 排队"）。
		volcanoProvider = &volcanoBridge{v: k8s.NewVolcanoWithDynamic(nil, k8s.VolcanoOptions{Enabled: false})}
		logger.Info("Volcano 队列快照已关闭（detail=disabled）")
	}

	// ---- 模型目录服务（GET /models 的数据源；D-81 两级：本地目录优先、探针兜底）----
	var modelProber api.ModelProber
	probeImage := cfg.ModelProbeImage
	if probeImage == "" {
		probeImage = builtinProbeImage(ctx, reg)
	}
	if probeImage == "" {
		probeImage = modelprobe.DefaultImage
	}
	if probeClient, err := k8s.NewClientset(k8s.Options{Kubeconfig: cfg.Kubeconfig}); err == nil {
		modelProber = modelprobe.New(probeClient, probeImage, cfg.ModelProbeTTL, logger)
		logger.Info("模型目录探针就绪",
			"image", probeImage, "ttl", cfg.ModelProbeTTL,
			"local_dir", cfg.ModelCatalogDir, "local_claim", cfg.ModelCatalogClaim)
	} else {
		logger.Warn("模型目录探针未接线（GET /models 降级 available:false）", "err", err)
	}

	// ---- 镜像目录（GET /images、/images/tags 的数据源；D-90）----
	// 未配置 AG_HARBOR_URL 或客户端构造失败 → 端点回 available:false，前端镜像字段退回手填。
	var imageCatalog api.ImageCatalog
	if cfg.HarborURL == "" {
		logger.Info("镜像目录未配置（AG_HARBOR_URL 为空，GET /images 降级 available:false）")
	} else if imgClient, err := imagereg.NewClient(imagereg.Options{
		BaseURL:             cfg.HarborURL,
		Username:            cfg.HarborUsername,
		Password:            cfg.HarborPassword,
		CAFile:              cfg.HarborCAFile,
		Insecure:            cfg.HarborInsecure,
		Timeout:             cfg.HarborTimeout,
		ExcludeRepositories: cfg.HarborExcludeRepositories,
	}); err != nil {
		logger.Warn("镜像目录未接线（GET /images 降级 available:false）", "err", err)
	} else {
		if cfg.HarborInsecure {
			logger.Warn("镜像目录：AG_HARBOR_INSECURE=true，跳过 TLS 证书校验（仅排障用）")
		}
		imageCatalog = imagereg.NewCatalog(imgClient, cfg.HarborCacheTTL, logger)
		logger.Info("镜像目录就绪", "registry", imgClient.Host(), "ttl", cfg.HarborCacheTTL,
			"authenticated", cfg.HarborUsername != "",
			"exclude_repositories", cfg.HarborExcludeRepositories)
	}

	// ---- 观测层（资源池 / 服务 / 阻塞诊断；观测指南 §3.5）----
	// 降级互不连坐：Genet 配置缺失只降 Genet 源，K8s 源照常（§3.3）。
	observeProvider := buildObserveProvider(cfg, st, logger)

	// ---- runner Pod 快照（#178：Pod 未就绪时「在等什么」）----
	// 只读 pods/events list；与 executor 同源取 client + namespace（runner Job 就在那个 ns）。
	// 未接 K8s 时端点回 available=false，不影响主流程。
	var runnerPods *runnerpod.Observer
	if podClient, podNS, err := k8s.New(k8s.Options{Kubeconfig: cfg.Kubeconfig}); err == nil {
		runnerPods = runnerpod.New(runnerpod.NewClientSource(podClient), podNS)
		logger.Info("runner Pod 快照就绪", "namespace", podNS)
	} else {
		logger.Warn("runner Pod 快照未接线（GET /runners/{seq}/pod 降级 available:false）", "err", err)
	}

	// ---- HTTP ----
	srv := api.New(api.Deps{
		Config: cfg, Store: st, Machines: machines,
		Catalog:       reg,
		CleanReplayer: scheduler,
		Logger:        logger,
		WebUI:         webui.FS(), Version: version,
		Volcano:        volcanoProvider,
		Observe:        observeProvider,
		RunnerPods:     runnerPods,
		Skipper:        scheduler,
		SharedMountsFn: sharedMountsFn,
		ModelProbe:     modelProber,
		ImageCatalog:   imageCatalog,
	})
	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if cfg.Role.RunsAPI() {
		go func() {
			logger.Info("API 监听", "addr", cfg.HTTPAddr, "prefix", cfg.APIPrefix)
			if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				runErr = pushErr(runErr, err)
			}
		}()
	} else {
		logger.Info("ROLE 不含 api，跳过 HTTP 监听", "role", cfg.Role)
	}

	if cfg.Role.RunsCollector() {
		logger.Warn("collector 独立角色未实现：部署 POD 日志由 controller 内嵌 logcollect 采集（§7.2 M1），Lease 选主/多副本续采留 M2")
	}
	if runErr == nil {
		runErr = make(chan error, 1)
	}

	select {
	case <-ctx.Done():
		logger.Info("收到退出信号，开始优雅退出")
	case err := <-runErr:
		stop()
		if err != nil {
			logger.Error("子任务退出", "err", err)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("HTTP 关闭超时", "err", err)
	}
	logger.Info("argusd 退出")
	return nil
}

// builtinProbeImage 取注册表里内置 exist-deploy 的最高版本镜像（D-81：探针镜像随 Runner 发版，
// 内网只需一个仓库）。注册表里没有它时返回空，调用方回落 modelprobe.DefaultImage。
func builtinProbeImage(ctx context.Context, reg *registry.Registry) string {
	specs, err := reg.List(ctx, string(domain.RoleDeploy), false)
	if err != nil {
		return ""
	}
	best, bestVer := "", ""
	for _, s := range specs {
		if s.Name != registry.BuiltinExistDeployName || s.Image == "" {
			continue
		}
		if best == "" || domain.VersionLess(bestVer, s.Version) {
			best, bestVer = s.Image, s.Version
		}
	}
	return best
}

func pushErr(ch chan error, err error) chan error {
	if ch == nil {
		ch = make(chan error, 1)
	}
	select {
	case ch <- err:
	default:
	}
	return ch
}

// buildScheduler 装配编排层；没有可用的 K8s 客户端时返回错误（由调用方降级）。
func buildScheduler(ctx context.Context, cfg *config.Config, st *store.Store,
	machines *store.Machines, reg *registry.Registry, validator *report.Validator, logger *slog.Logger) (*orchestrator.Scheduler, error) {

	client, namespace, err := k8s.New(k8s.Options{Kubeconfig: cfg.Kubeconfig})
	if err != nil {
		return nil, err
	}
	// 执行层装配（S2 已落地：*executor.Executor 满足 ports.Executor）。
	// 执行层装配（S2 已落地：*executor.Executor 满足 ports.Executor）。
	// TmpSizeLimit：Runner /tmp emptyDir 上限（AG_RUNNER_TMP_SIZE_LIMIT，D-86；
	// 256Mi 编译期常量在真实语料下写满 → kubelet Evicted，2026-12-02 SHW5）。
	exec := executor.NewWithNamespace(client, namespace, executor.Options{
		TmpSizeLimit: cfg.RunnerTmpSizeLimit,
	})

	// GC 接回（execution §6.3）：维护 tick 周期调 executor.CollectGarbage。
	// stale 回调引用 sched 变量（New 之后赋值；GC tick 首轮在 GCInterval 之后，
	// 届时 sched 已非 nil）。间隔用编排层默认（DefaultGCInterval = 5m）。
	var sched *orchestrator.Scheduler
	sched, err = orchestrator.New(orchestrator.Options{
		Store:     st,
		Machines:  machines,
		Executor:  exec,
		Validator: validator,
		PodLogs:   exec, // executor 实现 ports.PodLogSource：部署 POD 日志采集的数据源（D-59/§7.2）
		Config: orchestrator.Config{
			Namespace:                    namespace,
			StorageRoot:                  cfg.StorageRoot,
			GenetBaseURL:                 cfg.GenetBaseURL,
			StoragePVC:                   cfg.StoragePVC,
			ClusterName:                  cfg.ClusterName,
			SharedMounts:                 cfg.SharedMounts,
			SharedMountsFn:               sharedMountsFromStore(st),
			SharedMountsDisabledProfiles: disabledSharedMountProfiles(cfg),
			MaxGlobalConcurrency:         cfg.MaxGlobalConcurrency,
			AttemptMax:                   cfg.AttemptMax,
			RunnerTimeoutMax:             cfg.RunnerTimeoutMax,
			DeployTimeout:                cfg.DeployTimeout,
			ReconcileInterval:            cfg.ReconcileInterval,
			LogSegmentMaxBytes:           cfg.LogSegmentMaxBytes,
			GCEnabled:                    cfg.JobGCEnabled,
			GCTick: (&gcTicker{st: st, exec: exec, deployWindow: cfg.DeployTimeout,
				stale: func(ctx context.Context, taskID string, attemptNo, seq int) error {
					return sched.MarkStaleRunnerTimeout(ctx, taskID, attemptNo, seq)
				}}).Tick,
		},
		Logf: func(format string, args ...any) {
			logger.Info(fmt.Sprintf(format, args...), "component", "orchestrator")
		},
	})
	if err != nil {
		return nil, err
	}
	// 注册表周期重扫（K-3 的"启动扫描 + 定期重扫"，不做运行时注册）。
	go func() {
		if _, err := reg.Load(ctx, resolveRunnersDir(cfg.RunnersDir, logger)); err != nil && ctx.Err() == nil {
			logger.Warn("Runner 重扫失败（沿用上一次的注册表）", "err", err)
		}
	}()
	_ = ctx
	return sched, nil
}

// volcanoBridge 把 k8s.Volcano（S2 范围，不改）适配成 api.VolcanoProvider。
// 字段集合逐字一致，纯类型搬运；k8s 侧改字段时这里编译会先挂。
type volcanoBridge struct {
	v *k8s.Volcano
}

func (b *volcanoBridge) VolcanoSnapshot(ctx context.Context) api.VolcanoSnapshot {
	snap := b.v.VolcanoSnapshot(ctx)
	out := api.VolcanoSnapshot{Available: snap.Available, Detail: snap.Detail, Stale: snap.Stale}
	out.Queues = make([]api.VolcanoQueue, 0, len(snap.Queues))
	for _, q := range snap.Queues {
		out.Queues = append(out.Queues, api.VolcanoQueue{
			Name: q.Name, State: q.State, Capability: q.Capability, Allocated: q.Allocated,
			PendingJobs: q.PendingJobs, LongestWaitSeconds: q.LongestWaitSeconds, Reason: q.Reason,
		})
	}
	return out
}

// buildObserveProvider 装配观测层（观测指南 §3.5 / B4）：
// Genet 只读客户端 + 20s TTL 快照 + K8s 采集器 → observe.Composer。
// 任何一处构造失败只降对应源（降级互不连坐），不让 argusd 拒绝启动。
func buildObserveProvider(cfg *config.Config, st *store.Store, logger *slog.Logger) api.ObserveProvider {
	if !cfg.ObserveEnabled {
		logger.Info("观测层已关闭（AG_OBSERVE_ENABLED=false），观测端点降级 disabled")
		return observe.NewComposer(nil, nil, nil, observe.Options{})
	}

	var (
		genetSource observe.GenetSnapshooter
		direct      observe.GenetDirect
	)
	if cfg.GenetObserveURL != "" {
		if cfg.GenetObserveInsecure {
			logger.Warn("AG_GENET_INSECURE=true：跳过 Genet 证书校验（仅排障用，正式环境请配置 AG_GENET_CA_FILE）")
		}
		client, err := genet.NewClient(genet.Options{
			BaseURL: cfg.GenetObserveURL, APIKey: cfg.GenetObserveAPIKey,
			CAFile: cfg.GenetObserveCAFile, Insecure: cfg.GenetObserveInsecure,
			Timeout: cfg.GenetObserveTimeout,
		})
		if err != nil {
			logger.Warn("Genet 观测客户端构造失败（Genet 源降级 disabled）", "err", err)
		} else {
			genetSource = genet.NewSnapshooter(client, genet.SnapshotOptions{
				Enabled: true,
				TTL:     cfg.GenetObservePollInterval,
				Timeout: cfg.GenetObserveTimeout,
				Logger:  logger,
			})
			direct = client
			logger.Info("Genet 观测源就绪", "url", cfg.GenetObserveURL,
				"poll_interval", cfg.GenetObservePollInterval, "insecure", cfg.GenetObserveInsecure)
		}
	} else {
		logger.Info("AG_GENET_URL 未配置：Genet 观测源降级 disabled（与 runner 的 AG_GENET_BASE_URL 是两个配置，红线 #12）")
	}

	var k8sSource observe.K8sSnapshooter
	if obs, err := k8s.NewObserverFromEnv(k8s.Options{Kubeconfig: cfg.Kubeconfig}, k8s.ObserveOptions{
		Enabled:          true,
		Namespaces:       cfg.K8sObserveNamespaces,
		PoolNodeSelector: cfg.K8sPoolNodeSelector,
		ReserveRatio:     cfg.K8sReserveRatio,
		EventWindow:      cfg.ObserveEventWindow,
		Logger:           logger,
	}); err != nil {
		logger.Warn("K8s 观测采集器构造失败（K8s 源降级 disabled）", "err", err)
	} else {
		k8sSource = obs
		logger.Info("K8s 观测源就绪", "namespaces", cfg.K8sObserveNamespaces,
			"pool_node_selector", cfg.K8sPoolNodeSelector, "event_window", cfg.ObserveEventWindow)
		if cfg.K8sPoolNodeSelector == "" {
			// 自动识别没有"池"的概念：多租户 / 多卡型集群会把别的节点算进资源池（物理量虚高）。
			logger.Warn("AG_K8S_POOL_NODE_SELECTOR 未配置：池节点按「带加速卡的节点」自动识别，" +
				"集群里其它业务或其它卡型的节点也会被算进资源池；生产环境请显式配置")
		}
	}

	return observe.NewComposer(genetSource, k8sSource, direct, observe.Options{
		ReserveRatio:  cfg.K8sReserveRatio,
		TaskByRelease: taskByReleaseFn(st),
	})
}

// taskByReleaseFn 把 store 的 release 反查适配成观测层的 owned_by 判定（§4.3）。
// 查询失败/查不到都返回 false（owned_by=external，不瞎猜）。
func taskByReleaseFn(st *store.Store) func(context.Context, string) (string, bool) {
	if st == nil {
		return nil
	}
	return func(ctx context.Context, release string) (string, bool) {
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		id, ok, err := st.Tasks.FindTaskIDByReleaseName(qctx, nil, release)
		if err != nil || !ok {
			return "", false
		}
		return id, true
	}
}

// resolveRunnersDir 在默认相对路径不存在时向上找仓库里的 runners/（本地 go run 友好）。
func resolveRunnersDir(dir string, logger *slog.Logger) string {
	candidates := []string{dir}
	if !filepath.IsAbs(dir) {
		candidates = append(candidates, filepath.Join("..", dir), filepath.Join("..", "..", dir))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			if c != dir {
				logger.Info("RunnersDir 已回退解析", "configured", dir, "resolved", c)
			}
			return c
		}
	}
	return dir
}

// parseFlags 解析 `--key=value` / `--key value` 形式的参数；未知参数忽略。
func parseFlags(args []string) map[string]string {
	out := make(map[string]string, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			continue
		}
		kv := strings.TrimPrefix(a, "--")
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			out[kv] = args[i+1]
			i++
			continue
		}
		out[kv] = "true"
	}
	return out
}

// runMigrate 执行 `argusd migrate up`：只跑迁移并退出（Helm hook Job 用）。
func runMigrate(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)
	if len(args) > 0 && args[0] != "up" {
		return fmt.Errorf("不支持的 migrate 子命令 %q（只支持 up）", args[0])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	st, err := store.New(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer st.Close()
	version, err := store.CheckSchemaVersion(ctx, st.Pool())
	if err != nil {
		return err
	}
	logger.Info("数据库迁移完成", "schema_version", version)
	return nil
}

func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lv})
	return slog.New(h)
}

// disabledSharedMountProfiles 解析 AG_SHARED_MOUNTS_DISABLED_PROFILES（逗号分隔的 Profile 名）。
//
// D-63 ③ 说"Execution Profile 可用 sharedMounts: false 关闭"，但 execution_profiles 表里还没有
// 这一列；先用环境变量表达同一语义，算子落在渲染层（JobSpec.SharedMountsDisabled）。
func disabledSharedMountProfiles(cfg *config.Config) map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Split(os.Getenv("AG_SHARED_MOUNTS_DISABLED_PROFILES"), ",") {
		if n := strings.TrimSpace(name); n != "" {
			out[n] = true
		}
	}
	return out
}

// sharedMountsFromStore 返回 D-65 的运行时来源闭包：读 shared_mounts 里启用中的行。
func sharedMountsFromStore(st *store.Store) func(context.Context) ([]domain.SharedMountSpec, error) {
	return func(ctx context.Context) ([]domain.SharedMountSpec, error) {
		return st.SharedMounts.EffectiveSpecs(ctx, nil)
	}
}

// preflightSharedMounts 检查每个统一挂载的 claimName 是否存在（D-63 ④）。
//
// **只告警，不 fail-fast**：存储是集群运维的事，平台只认 PVC 名（§10.4）。
func preflightSharedMounts(ctx context.Context, cfg *config.Config, st *store.Store, logger *slog.Logger) {
	// D-65：DB 是运行时真源；只有表为空时才用 env 种子（预检口径与渲染一致）。
	effective := cfg.SharedMounts
	if st != nil {
		if rows, err := st.SharedMounts.EffectiveSpecs(ctx, nil); err == nil && len(rows) > 0 {
			effective = rows
		}
	}
	if len(effective) == 0 {
		logger.Info("统一共享挂载未配置（D-63/D-65），Runner Job 不注入 /models")
		return
	}
	ns := cfg.Namespace
	client, err := k8s.NewClientset(k8s.Options{Kubeconfig: cfg.Kubeconfig})
	if err != nil {
		logger.Warn("统一共享挂载 preflight 跳过：K8s 客户端不可用", "err", err)
		return
	}
	for _, sm := range effective {
		if _, perr := client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, sm.ClaimName, metav1.GetOptions{}); perr != nil {
			logger.Warn("统一共享挂载的 PVC 不存在（继续启动：Pod 会 Pending，由 Runner 报路径不存在）",
				"mountPath", sm.MountPath, "claimName", sm.ClaimName, "namespace", ns, "err", perr)
			continue
		}
		logger.Info("统一共享挂载就绪", "mountPath", sm.MountPath, "claimName", sm.ClaimName, "namespace", ns, "readOnly", sm.ReadOnly)
	}
}
