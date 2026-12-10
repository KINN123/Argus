{{/*
标签与命名。约定：
  - name      = Chart.Name（argus），可用 nameOverride 覆盖
  - fullname  = <release>-<name>，除非 release 名已包含 chart 名
  - selectorLabels 一旦发布**不能改**（Deployment selector 不可变）
*/}}
{{- define "argus.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "argus.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "argus.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "argus.labels" -}}
helm.sh/chart: {{ include "argus.chart" . }}
{{ include "argus.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: argus
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{- define "argus.selectorLabels" -}}
app.kubernetes.io/name: {{ include "argus.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "argus.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "argus.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
镜像引用：digest 优先（W-8「tag 与 digest 二选一」；release 环境强制 digest）。
两者都没给时直接 fail，避免渲染出一个 `repo:` 的空标签。
*/}}
{{- define "argus.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else if .Values.image.tag }}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag }}
{{- else }}
{{- fail "image.tag 或 image.digest 必须给一个（生产请用 digest）" }}
{{- end }}
{{- end }}

{{/*
产物 PVC 名：Runner Job 渲染时也必须写这个名（否则 invalid job spec: storage PVC is required）。
persistence.existingClaim 优先，其次本 chart 创建的 PVC 名。
*/}}
{{- define "argus.storageClaim" -}}
{{- if .Values.persistence.existingClaim }}
{{- .Values.persistence.existingClaim }}
{{- else }}
{{- printf "%s-storage" (include "argus.fullname" .) }}
{{- end }}
{{- end }}

{{- define "argus.executorNamespace" -}}
{{- default .Release.Namespace .Values.config.executorNamespace }}
{{- end }}

{{/*
字节数配置（config.resultMaxBytes 等）的渲染期解析与校验（#296）。
接受三类写法，统一渲染成**纯十进制字节数**：
  - values.yaml 里未加引号的数字（Helm 会解成 float64）
  - 纯数字字符串          "104857600"
  - 带单位的字符串        "100MiB" / "100MIB" / "10GiB"（大小写不敏感，KiB/MiB/GiB/KB/MB/GB）
非法值在 `helm template` / `helm upgrade` 阶段直接 fail，并给出可操作的错误文案，
而不是把原样字符串塞进容器、等 argusd 启动时才报 config 解析失败（CrashLoopBackOff）。
*/}}
{{- define "argus.bytes" -}}
{{- $raw := . -}}
{{- if or (kindIs "int" $raw) (kindIs "int64" $raw) (kindIs "float64" $raw) -}}
  {{- $n := int64 $raw -}}
  {{- if lt $n 1 -}}
    {{- fail (printf "字节数必须是正整数，实际 %v" $raw) -}}
  {{- end -}}
  {{- $n -}}
{{- else if kindIs "string" $raw -}}
  {{- $s := trim $raw -}}
  {{- /* 防御：values 被多包一层引号（"100MiB"）时先剥掉，别把它当成非法值。 */ -}}
  {{- if and (hasPrefix "\"" $s) (hasSuffix "\"" $s) -}}
    {{- $s = trimSuffix "\"" (trimPrefix "\"" $s) -}}
  {{- else if and (hasPrefix "'" $s) (hasSuffix "'" $s) -}}
    {{- $s = trimSuffix "'" (trimPrefix "'" $s) -}}
  {{- end -}}
  {{- $s = lower $s -}}
  {{- if regexMatch "^[0-9]+$" $s -}}
    {{- $n := int64 $s -}}
    {{- if lt $n 1 -}}
      {{- fail (printf "字节数必须 >0，实际 %q" $raw) -}}
    {{- end -}}
    {{- $n -}}
  {{- else if regexMatch "^[0-9]+(\\.[0-9]+)?[[:space:]]*(kib|mib|gib|kb|mb|gb)$" $s -}}
    {{- $mult := 1.0 -}}
    {{- if hasSuffix "kib" $s -}}
      {{- $mult = 1024.0 -}}
      {{- $s = trimSuffix "kib" $s -}}
    {{- else if hasSuffix "mib" $s -}}
      {{- $mult = 1048576.0 -}}
      {{- $s = trimSuffix "mib" $s -}}
    {{- else if hasSuffix "gib" $s -}}
      {{- $mult = 1073741824.0 -}}
      {{- $s = trimSuffix "gib" $s -}}
    {{- else if hasSuffix "kb" $s -}}
      {{- $mult = 1000.0 -}}
      {{- $s = trimSuffix "kb" $s -}}
    {{- else if hasSuffix "mb" $s -}}
      {{- $mult = 1000000.0 -}}
      {{- $s = trimSuffix "mb" $s -}}
    {{- else -}}
      {{- $mult = 1000000000.0 -}}
      {{- $s = trimSuffix "gb" $s -}}
    {{- end -}}
    {{- $n := int64 (mulf (float64 (trim $s)) $mult) -}}
    {{- if lt $n 1 -}}
      {{- fail (printf "字节数必须 >0，实际 %q" $raw) -}}
    {{- end -}}
    {{- $n -}}
  {{- else -}}
    {{- fail (printf "字节数 %q 不合法：允许纯数字，或带单位 KiB/MiB/GiB/KB/MB/GB（大小写不敏感），如 104857600 / 100MiB" $raw) -}}
  {{- end -}}
{{- else -}}
  {{- fail (printf "字节数类型不支持（%T）：请给数字或字符串，如 104857600 / 100MiB" $raw) -}}
{{- end -}}
{{- end }}

{{/*
必填项校验（渲染期就失败，而不是等 Pod CrashLoop）。
*/}}
{{- define "argus.validate" -}}
{{- if eq .Values.config.authMode "oidc" }}
{{- if not .Values.oidc.issuer }}
{{- fail "config.authMode=oidc 必须给 oidc.issuer（统一身份源地址，D-51）" }}
{{- end }}
{{- if not .Values.oidc.clientID }}
{{- fail "config.authMode=oidc 必须给 oidc.clientID（Argus 独立 client，D-51）" }}
{{- end }}
{{- if not .Values.oidc.clientSecretRef.name }}
{{- fail "config.authMode=oidc 必须给 oidc.clientSecretRef.name（client secret 只走 Secret）" }}
{{- end }}
{{- if not .Values.session.secretRef.name }}
{{- fail "config.authMode=oidc 必须给 session.secretRef.name（会话 HMAC 密钥 ≥32 字节，只走 Secret）" }}
{{- end }}
{{- else if eq .Values.config.authMode "oauth2" }}
{{- if not .Values.oauth2.authorizeURL }}
{{- fail "config.authMode=oauth2 必须给 oauth2.authorizeURL（授权端点）" }}
{{- end }}
{{- if not .Values.oauth2.tokenURL }}
{{- fail "config.authMode=oauth2 必须给 oauth2.tokenURL（换 token 端点）" }}
{{- end }}
{{- if not .Values.oauth2.userinfoURL }}
{{- fail "config.authMode=oauth2 必须给 oauth2.userinfoURL（用户档案端点）" }}
{{- end }}
{{- if not .Values.oidc.clientID }}
{{- fail "config.authMode=oauth2 必须给 oidc.clientID（oauth2 复用 AG_OIDC_CLIENT_ID）" }}
{{- end }}
{{- if not .Values.oidc.redirectURL }}
{{- fail "config.authMode=oauth2 必须给 oidc.redirectURL（必须与 IdP 登记的 callback **逐字节**一致）" }}
{{- end }}
{{- if not .Values.oidc.clientSecretRef.name }}
{{- fail "config.authMode=oauth2 必须给 oidc.clientSecretRef.name（client secret 只走 Secret）" }}
{{- end }}
{{- if not .Values.session.secretRef.name }}
{{- fail "config.authMode=oauth2 必须给 session.secretRef.name（会话 HMAC 密钥 ≥32 字节，只走 Secret）" }}
{{- end }}
{{- else if eq .Values.config.authMode "dev" }}
{{- if not (has .Values.config.env (list "dev" "local")) }}
{{- fail "config.authMode=dev 只能与 config.env=dev|local 一起用（dev 模式下任何人都是 admin）" }}
{{- end }}
{{- else }}
{{- fail "config.authMode 只能是 oidc|oauth2|dev" }}
{{- end }}
{{- if eq .Values.config.deployProvider "genet" }}
{{- if not .Values.genet.baseURL }}
{{- fail "config.deployProvider=genet 必须给 genet.baseURL（Genet Open API 地址）" }}
{{- end }}
{{- if not .Values.genet.apiKeySecretRef.name }}
{{- fail "config.deployProvider=genet 必须给 genet.apiKeySecretRef.name（Bearer key 只走 Secret）" }}
{{- end }}
{{- end }}
{{- if and (not .Values.database.existingSecret) (not .Values.database.dsn) }}
{{- fail "database.existingSecret 必须给（DB DSN 含口令，不允许明文进 ConfigMap）" }}
{{- end }}
{{- if and .Values.database.existingSecret .Values.database.dsn }}
{{- fail "database.existingSecret 与 database.dsn 只能选一个" }}
{{- end }}
{{- end }}

{{/*
部署形态校验（PR #35 评审 2/5）：
  - controller 必须**单活**（04-process-view §2：调度/对账/watchdog/GC 都靠 Lease 单活），
    而代码里没有 leader election —— 所以 `role=all|controller` 且副本 > 1 直接渲染失败。
  - 产物存储是硬依赖（executor 渲染 Job 时写 `storage PVC`，缺了 Job 起不来），
    不允许 `persistence.enabled=false` 且没有 existingClaim 的"半残"组合。
*/}}
{{- define "argus.validateTopology" -}}
{{- $replicas := int .Values.replicaCount }}
{{- if and (gt $replicas 1) (or (eq .Values.role "all") (eq .Values.role "controller")) }}
{{- fail (printf "config.role=%s 且 replicaCount=%d：controller 必须单活（没有 leader election）。要水平扩请用 role=api + 独立的 controller 副本 1。" .Values.role $replicas) }}
{{- end }}
{{- if and (not .Values.persistence.enabled) (not .Values.persistence.existingClaim) }}
{{- fail "persistence：产物存储是硬依赖（Runner Job 必须挂 storage PVC）。请设 persistence.existingClaim（生产 RWX）或 persistence.enabled=true + storageClass。" }}
{{- end }}
{{- if and (eq .Values.config.authMode "oidc") (not .Values.oidc.redirectURL) }}
{{- fail "config.authMode=oidc 必须给 oidc.redirectURL（必须与 IdP 登记的 callback **逐字节**一致）" }}
{{- end }}
{{- if and (eq .Values.config.authMode "oidc") .Values.session.secure (not .Values.ingress.enabled) }}
{{- fail "session.secure=true 需要 HTTPS：要么开 ingress.enabled 并配 TLS，要么本地用 session.secure=false" }}
{{- end }}
{{- end }}