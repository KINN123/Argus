import type {
  AdminCluster,
  AdminSecret,
  ApiToken,
  ApiTokenCreated,
  ArtifactList,
  Attempt,
  AuditEntry,
  AuditQuery,
  BlockedStatus,
  CancelResult,
  Cluster,
  ClusterWrite,
  DashboardStats,
  DeployLogQuery,
  DeployLogs,
  DeploySnapshot,
  DeployYamlCreateRequest,
  DeployYamlDetail,
  DeployYamlEntry,
  DeployYamlUpdateRequest,
  DeployYamlVersion,
  DeployYamlVersionCreateRequest,
  DryRunResult,
  ExecutionProfile,
  Identity,
  ImageTags,
  ImageTree,
  LogChunk,
  ManifestSnapshot,
  Meta,
  ModelListing,
  Page,
  PodGroupsStatus,
  PoolStatus,
  ProfileWrite,
  QueueStatus,
  Report,
  Result,
  Runner,
  RunnerExecution,
  RunnerListQuery,
  RunnerPodSnapshot,
  SkipAccepted,
  SecretWrite,
  ServiceDetail,
  ServicesStatus,
  SharedMount,
  SharedMountPatch,
  SharedMountWrite,
  SubmitResult,
  Task,
  TaskDetail,
  TaskEvent,
  TaskFacets,
  TaskFacetsQuery,
  TaskListQuery,
  TaskManifest,
  TaskRetryAccepted,
} from './types'

/** 日志读取参数（07 §5.2：`?stream=&offset=&limit=&follow=`）。 */
export interface LogOptions {
  /** attempt 序号；缺省取最新 attempt */
  attempt?: number
  stream?: 'stdout' | 'stderr'
  /** 字节偏移，向上翻页用 */
  offset?: number
  /** 行数上限（服务端单次 ≤ 64 KiB） */
  limit?: number
  /** 首屏尾部行数 */
  tail?: number
  follow?: boolean
}

/**
 * 前端唯一的服务端入口。页面与 hook 只依赖这个接口，
 * 真实实现（api/real.ts）与 mock 实现（api/mock.ts）在 api/index.ts 里二选一。
 *
 * 端点以 `server/api/openapi.yaml`（schema 2.0）为准（MVP 子集）：
 * `/meta`、`/me`、`POST /tasks`(+`?dry_run=true`)、`GET /tasks`、`GET /tasks/{id}`、
 * `POST /tasks/{id}/cancel`、`POST /tasks/{id}/retry`、`GET /tasks/{id}/events`(SSE)、
 * `GET /tasks/{id}/events/history`、`GET /tasks/{id}/deploy`、`GET /tasks/{id}/deploy/logs`、
 * `GET /tasks/{id}/runners`、`GET /tasks/{id}/runners/{seq}`(+`/result`、`/logs`、`/artifacts`)、
 * `GET /tasks/{id}/attempts`、`GET /tasks/{id}/attempts/{n}/runners/{seq}`(+`/result`、`/logs`)、
 * `GET /tasks/{id}/report`、`GET /tasks/{id}/report.md`、`GET /tasks/{id}/artifacts`、
 * `GET /runners`、`GET /runners/{name}`、`GET /clusters`、`GET /queue-status`。
 */
export interface Api {
  /* 身份与元信息（OIDC 会话时 getIdentity 会把 csrf_token 收进内存） */
  getIdentity(): Promise<Identity>
  getMeta(): Promise<Meta>
  // 没有 logout：平台不自建会话体系（§12.1），`/auth/logout` 只在 OIDC 模式存在、dev 部署
  // 必然 404——「登出」已改为「刷新登录状态」（重新 getIdentity，#161）。

  /* 访问令牌 PAT（D-79 / 07 §2.5）：Agent / CLI / MCP 的机器凭据，管理**自己的** */
  /** `GET /api/v1/tokens`：自己的令牌列表（无明文，preview 前 12 字符；含已吊销） */
  listTokens(): Promise<ApiToken[]>
  /**
   * `POST /api/v1/tokens`：创建令牌，201 应答里的 `token` 明文**只在本次响应出现**。
   * `expiresInDays` 缺省 = 服务端上限（AG_PAT_MAX_TTL_DAYS，默认 90）。
   */
  createToken(name: string, expiresInDays?: number): Promise<ApiTokenCreated>
  /** `DELETE /api/v1/tokens/{id}`：吊销自己的令牌（立即失效，幂等；他人的 404） */
  revokeToken(id: string): Promise<ApiToken>

  /* Task 列表 / facets（UI 走 offset 分页拿「第几页 / 共几页」） */
  listTasks(query?: TaskListQuery): Promise<Page<Task>>
  /** `GET /tasks/facets`：表头列筛选的候选值与计数（过滤参数与 listTasks 同名同义） */
  listTaskFacets(query?: TaskFacetsQuery): Promise<TaskFacets>

  /* Task 详情 / 取消 / 重试 */
  /** 详情带 `attempts: Attempt[]` 与最新 attempt 的 `runners: RunnerExecution[]` */
  getTask(id: string): Promise<TaskDetail>
  /** 取消：先终止当前 runner → service-clean（若含部署）→ 落 canceled */
  cancelTask(id: string): Promise<CancelResult>
  /** `POST /tasks/{id}/runners/{seq}/skip`（D-84）：手动跳过单个 runner（含 running），Task 继续；202 本次落库 / 200 已 skipped */
  skipRunner(id: string, seq: number, query?: { attempt?: number }): Promise<SkipAccepted>
  /** 整 Task 重试 = 新 attempt 全量重跑含 fresh deploy（§7.8）；409 ATTEMPT_EXHAUSTED = 达上限 */
  retryTask(id: string): Promise<TaskRetryAccepted>

  /* attempt 与 runner 执行记录（Task 级缺省最新 attempt；attempt 级权威定位） */
  listTaskAttempts(taskId: string): Promise<Attempt[]>
  /** `GET /tasks/{id}/runners`：最新 attempt 的 runner 列表（按 seq 升序） */
  listTaskRunners(taskId: string, query?: { attempt?: number }): Promise<RunnerExecution[]>
  /** `GET /tasks/{id}/runners/{seq}`：单个 runner 执行详情（缺省最新 attempt） */
  getTaskRunner(taskId: string, seq: number, query?: { attempt?: number }): Promise<RunnerExecution>
  /**
   * `GET /tasks/{id}/runners/{seq}/result`：该 runner 的 `result.json` 原文（附录 A schema 2.0）。
   * 产物三选一（D-74）：只产出 html/csv 的 runner 没有 result.json，端点 404（`detail.produced[]`）。
   */
  getRunnerResult(taskId: string, seq: number, query?: { attempt?: number }): Promise<Result>
  /** `GET /tasks/{id}/runners/{seq}/logs`：runner 日志明文（offset 字节游标） */
  getRunnerLogs(taskId: string, seq: number, opts?: LogOptions): Promise<LogChunk>
  /** `GET /tasks/{id}/runners/{seq}/pod`（#178）：Pod 快照——未就绪时「在等什么」；available=false 是数据不是错误 */
  getRunnerPod(taskId: string, seq: number, query?: { attempt?: number }): Promise<RunnerPodSnapshot>
  /** `GET /tasks/{id}/runners/{seq}/artifacts`：runner 级产物清单 */
  listRunnerArtifacts(taskId: string, seq: number, query?: { attempt?: number }): Promise<ArtifactList>

  /* Deploy：快照（deploy-state 副本 / 排队水位 / Pod 拓扑）+ 按 Pod 分页签的日志（含 gap 标记） */
  getTaskDeploy(taskId: string): Promise<DeploySnapshot>
  /** `GET /tasks/{id}/deploy/logs`：排队期返回 `pods: []` + `message`，不是 404 */
  getTaskDeployLogs(taskId: string, query?: DeployLogQuery): Promise<DeployLogs>

  /* 事件（SSE 见 api/sse.ts；这里是回放接口，也是降级轮询的来源） */
  getEventsHistory(taskId: string, sinceSeq?: number): Promise<TaskEvent[]>

  /* Runner 目录：只读（注册靠目录扫描，没有运行时管理端点） */
  listRunners(query?: RunnerListQuery): Promise<Runner[]>
  getRunner(name: string): Promise<Runner>

  /**
   * `GET /tasks/{id}/manifest`（C-8.2）：提交原文 + 冻结解析快照。
   * 「重试 = 带参重新提交」（D-76）：把 manifest 回填进提交页，可改后提交为新 Task（新 ID）。
   */
  getTaskManifest(taskId: string): Promise<ManifestSnapshot>

  /* 集群与队列（只读） */
  listClusters(): Promise<Cluster[]>
  getQueueStatus(): Promise<QueueStatus>

  /* 观测层（资源池/服务/阻塞诊断，只读；降级是数据不是错误——降级返回 200，
     只有对象不存在 404；未知数值 -1，页面渲染 `—`，绝不冒充 0） */
  /** `GET /pool`：卡数三口径分开（配额/物理/实际可调度）+ 队列水位双口径 */
  getPool(): Promise<PoolStatus>
  /** `GET /podgroups`：池内 PodGroup 双源并集（reason 原文 + 诊断） */
  getPodGroups(): Promise<PodGroupsStatus>
  /** `GET /services`：Genet release 清单 + K8s Pod/事件合并 */
  getServices(): Promise<ServicesStatus>
  /** `GET /services/{release}`：详情（Genet 原始 JSON 内联）；不存在 404 */
  getService(name: string): Promise<ServiceDetail>
  /** `GET /blocked?limit=`：阻塞面板（按 layer 排序；limit 非法忽略，默认 50） */
  getBlocked(limit?: number): Promise<BlockedStatus>

  /* 提交（不做幂等 D-37：每次 POST 都创建新 Task） */
  submitTask(manifest: TaskManifest): Promise<SubmitResult>
  dryRun(manifest: TaskManifest): Promise<DryRunResult>

  /* 产物 */
  /** `GET /tasks/{id}/artifacts`：Task 级产物清单（`path` 可直接拼 `/files?path=` 下载） */
  listTaskArtifacts(taskId: string): Promise<ArtifactList>
  /** `GET /tasks/{id}/bundle`：整包下载（`application/zip`），必须走带鉴权的 fetch → Blob */
  downloadBundle(taskId: string): Promise<Blob>
  /** `GET /tasks/{id}/files?path=`：单文件下载（带鉴权） */
  downloadFile(taskId: string, path: string): Promise<Blob>

  /* 报告（契约内：`/tasks/{id}/report` 与 `/report.md`） */
  getTaskReport(taskId: string): Promise<Report>
  getTaskReportMd(taskId: string): Promise<string>

  /* Execution Profile（契约内只读；写走 /admin/profiles） */
  listProfiles(): Promise<ExecutionProfile[]>

  /* 共享挂载（D-65）：listSharedMounts 是 viewer 可读的只读视图（只回启用中），
     其余四个是 admin 写接口 */
  listSharedMounts(): Promise<SharedMount[]>
  listAdminSharedMounts(): Promise<SharedMount[]>
  createAdminSharedMount(body: SharedMountWrite): Promise<SharedMount>
  updateAdminSharedMount(name: string, body: SharedMountPatch): Promise<SharedMount>
  deleteAdminSharedMount(name: string): Promise<void>

  /** `GET /models?profile=`：/models 共享挂载下的模型目录名。
      `available:false` 不是错误（没有挂载点 / 探针失败），前端回退手输框。 */
  listModels(profile: string): Promise<ModelListing>

  /* 镜像目录（D-90，07 §5.9）：viewer+ 只读，argusd 代理 Harbor。
     `available:false` 不是错误（未配置 / 凭据无效 / 不可达 / 上游异常），前端退回手填。 */
  /** `GET /images?keyword=&limit=`：仓库树（namespace 目录 + image 叶子；标签不在树里） */
  listImages(keyword?: string, limit?: number): Promise<ImageTree>
  /** `GET /images/tags?image=&page=`：某个镜像（`project/repository`）某一页的标签名 */
  listImageTags(image: string, page?: number): Promise<ImageTags>

  /* 部署 YAML 库（D-89，07 §5.8）：读 viewer+、写 operator+；
     版本追加式不可变（没有改写 / 删除版本的端点），条目删除 = 归档（软删）。 */
  /** `GET /deploy-yamls`：未归档条目，按稳定序号升序 */
  listDeployYamls(): Promise<DeployYamlEntry[]>
  /** `GET /deploy-yamls/{entry_id}`：条目 + 全部版本元数据（不含 yaml 正文） */
  getDeployYaml(entryId: string): Promise<DeployYamlDetail>
  /** `GET /deploy-yamls/{entry_id}/versions/{version}`：单版本全文（`yaml` 可直接当 `deploy.input`） */
  getDeployYamlVersion(entryId: string, version: number): Promise<DeployYamlVersion>
  /** `POST /deploy-yamls`：建条目并写入首版 yaml（v1） */
  createDeployYaml(body: DeployYamlCreateRequest): Promise<DeployYamlEntry>
  /** `PATCH /deploy-yamls/{entry_id}`：只改元数据 */
  updateDeployYaml(entryId: string, body: DeployYamlUpdateRequest): Promise<DeployYamlEntry>
  /** `POST /deploy-yamls/{entry_id}/versions`：追加一个不可变的新版本 */
  createDeployYamlVersion(entryId: string, body: DeployYamlVersionCreateRequest): Promise<DeployYamlVersion>
  /** `DELETE /deploy-yamls/{entry_id}`：归档（204；行与全部版本保留） */
  archiveDeployYaml(entryId: string): Promise<void>

  /* 管理（P1，仅 admin） */
  listAdminClusters(): Promise<AdminCluster[]>
  createAdminCluster(body: ClusterWrite): Promise<AdminCluster>
  updateAdminCluster(name: string, body: ClusterWrite): Promise<AdminCluster>
  deleteAdminCluster(name: string): Promise<void>
  createProfile(body: ProfileWrite): Promise<ExecutionProfile>
  updateProfile(name: string, body: ProfileWrite): Promise<ExecutionProfile>
  deleteProfile(name: string): Promise<void>
  listAdminSecrets(): Promise<AdminSecret[]>
  createAdminSecret(body: SecretWrite): Promise<AdminSecret>
  listAudit(query?: AuditQuery): Promise<Page<AuditEntry>>

  /* 看板 KPI（P0 无 /board：由 /tasks + /runners + /queue-status 现算） */
  getDashboardStats(): Promise<DashboardStats>
}
