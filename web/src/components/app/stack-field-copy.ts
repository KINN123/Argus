/**
 * uc-stack 结构化视图的字段文案（D-90）。
 *
 * 口径与 `DEPLOY_FIELD_COPY` / runner.yaml 的 description 一致：**先说人话**（这是什么、填什么），
 * markdown 会在问号面板里渲染；`example` 既写进说明也用作输入框 placeholder。
 * 这里只描述"怎么填"，不做业务校验——`service.role` / `roles[].http.ports` 之类的语义仍归
 * Runner 预检（`values-check`），平台不解析。
 */

export interface StackFieldCopy {
  /** 控件上方的中文标签（缺省用 YAML 键名） */
  label: string
  /** 问号面板里的 markdown 说明 */
  hint: string
  /** 输入框占位（示例值） */
  placeholder?: string
}

/** 角色（`roles[]`）字段文案。 */
export const ROLE_FIELD_COPY: Record<string, StackFieldCopy> = {
  name: {
    label: '角色名',
    hint: '这个角色叫什么名字。同一份部署描述里必须唯一。\n\n例：`engine`、`prefill`、`decode`、`proxy`',
    placeholder: 'engine',
  },
  image: {
    label: '镜像',
    hint: '这个角色跑的容器镜像引用（`仓库/项目/镜像:标签`）。\n\n可以手填，也可以点「从镜像仓选择」从 Harbor 里挑。\n\n例：`registry.example.com/flash_stor/vllm-ascend:v0.30.0`',
    placeholder: 'registry.example.com/flash_stor/vllm-ascend:v0.30.0',
  },
  replicas: {
    label: '实例数',
    hint: '这个角色起几个独立实例。填 0 表示不部署。\n\n例：`1`',
    placeholder: '1',
  },
  podsPerInstance: {
    label: '每实例 Pod 数',
    hint: '一个实例由几个 Pod 组成（**含 leader**）。单机填 1；跨机合设填 2（leader + worker）。\n\n例：`1`',
    placeholder: '1',
  },
  launch: {
    label: '脚本调用方式',
    hint: '平台怎么调起这个角色的启动脚本。\n\n- `direct`：直接起（默认）\n- `localDP`：本机数据并行\n- `pdProxy`：PD 分离的代理角色（需要同时声明 `dependencies` 里的 prefill 与 decode）\n\n留空 = 不写这个键，继承默认 `direct`。',
  },
  http: {
    label: 'HTTP 端口',
    hint: '这个角色对外提供的 HTTP 端口（有序列表）。hostNetwork 下就是节点端口，**同节点两个 Pod 不能用同一个端口**。\n\n例：`8000`',
    placeholder: '8000',
  },
  servingPods: {
    label: '提供服务的 Pod',
    hint: '哪些 Pod 接收 HTTP 请求。\n\n- `allPods`：每个 Pod 都收\n- `leaderOnly`：只有 leader 收（跨机合设常用）\n\n留空 = 不写这个键。',
  },
  resources: {
    label: '计算资源',
    hint: '每个 Pod 申请（`requests`）与上限（`limits`）的资源。键是 K8s 资源名，值是数量字符串。\n\n推理角色通常要写加速卡，例如 `huawei.com/Ascend910: "8"`。\n\n不写 = 继承 `podDefaults`。',
  },
  script: {
    label: '启动命令',
    hint: '启动脚本在容器里的**绝对路径**，必须是下面「文件」里的某个路径。\n\n也可以分别填 leader / worker 两个路径（分角色脚本时）。\n\n例：`/uc-stack/engine.sh`',
    placeholder: '/uc-stack/engine.sh',
  },
  files: {
    label: '文件',
    hint: '挂进容器的文件：`容器内绝对路径` → `文件正文`。启动脚本、模型配置都放这里。\n\n例：`/uc-stack/engine.sh` → `#!/usr/bin/env bash\\nexec vllm serve …`',
    placeholder: '/uc-stack/engine.sh',
  },
  dependencies: {
    label: '依赖角色',
    hint: '这个角色要等哪些角色先起来（填角色名）。PD 分离的 `proxy` 角色通常依赖 `prefill` 与 `decode`。',
  },
}

/** 方案关系（顶层）字段文案。 */
export const TOP_FIELD_COPY: Record<string, StackFieldCopy> = {
  service: {
    label: '服务入口',
    hint: '平台按它找到对外提供服务的那个角色。`role` 必填——不写的话部署会一直等不到就绪。\n\n例：`{role: engine, type: ClusterIP, port: 80}`',
  },
  gang: {
    label: '联合调度（gang）',
    hint: '必须**同时**启动的角色集合（填角色名）。只放真正要一起起的角色；`proxy` 不要放进来。',
  },
  monitoring: {
    label: '监控',
    hint: '哪些角色纳入监控，以及是否创建 ServiceMonitor。',
  },
  queue: {
    label: 'Volcano 队列',
    hint: 'Pod 提交到哪个 Volcano 队列。队列不存在的话 Pod 会一直 Pending。\n\n例：`genet-exclusive`',
    placeholder: 'genet-exclusive',
  },
  podDefaults: {
    label: '公共 Pod 默认值',
    hint: '所有角色共享的 Pod 默认配置（资源、探针、安全上下文、镜像拉取策略）。角色自己的同名字段会覆盖它。',
  },
  podOverrides: {
    label: '各角色 Pod 覆盖',
    hint: '按角色名分别覆盖 `podDefaults` 里的字段。',
  },
  environment: {
    label: '公共环境',
    hint: '跨角色的环境配置：`queue`（Volcano 队列）、`nodeEnv`（按节点的环境变量）、`podTemplate` 等。',
  },
}

/** `roles[].launch` 取值。 */
export const LAUNCH_OPTIONS = ['direct', 'localDP', 'pdProxy'] as const

/** `roles[].http.servingPods` 取值。 */
export const SERVING_PODS_OPTIONS = ['allPods', 'leaderOnly'] as const

/** 资源键的常用候选（只是建议，键可以随便填）。 */
export const RESOURCE_KEY_SUGGESTIONS = [
  'cpu',
  'memory',
  'ephemeral-storage',
  'huawei.com/Ascend910',
  'nvidia.com/gpu',
  'hugepages-2Mi',
] as const

/** 结构化视图里由专用控件管理的顶层键（其余进通用字段树）。 */
export const MANAGED_TOP_KEYS = ['roles', 'service', 'gang', 'monitoring', 'environment', 'podDefaults', 'podOverrides'] as const

/** 角色里由专用控件管理的键（其余进通用字段树）。 */
export const MANAGED_ROLE_KEYS = [
  'name',
  'image',
  'replicas',
  'podsPerInstance',
  'launch',
  'http',
  'resources',
  'script',
  'files',
  'dependencies',
] as const
