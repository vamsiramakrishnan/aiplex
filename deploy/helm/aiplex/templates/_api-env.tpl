{{/*
The API's environment variables that the chart sets itself, as a YAML list.
api.yaml leaves out those that api.env sets. Names whose value the chart checks
are refused in api.env.
*/}}
{{- define "aiplex.api.env" -}}
{{- $env := .Values.api.env | default dict }}
{{- $anvil := (.Values.anvil | default dict).enabled }}
{{- if .Values.api.baicProcessVerifier }}
- name: AIPLEX_BAIC_PROCESS_VERIFIER_FILE
  value: /etc/aiplex/baic/verifier.json
{{- end }}
{{- if .Values.api.bootstrapAdminGroup }}
- name: AIPLEX_ROLE_BINDINGS_FILE
  value: /etc/aiplex/bootstrap/roles.json
{{- end }}
{{- if ne (toString (get $env "PORT" | default "8080")) "8080" }}{{ fail "api.env.PORT must be 8080: the Service, the probes and the network policies use that port" }}{{ end }}
- name: PORT
  value: "8080"
{{- with .Values.api.goMemLimit }}
{{- if not (regexMatch "^[0-9]+(B|KiB|MiB|GiB|TiB)?$" (toString .)) }}{{ fail "api.goMemLimit must be a Go memory limit such as 900MiB" }}{{ end }}
{{- if hasKey $env "GOMEMLIMIT" }}{{ fail "set api.goMemLimit or api.env.GOMEMLIMIT, not both" }}{{ end }}
{{- /* Soft heap limit below the container limit: the GC works harder
       instead of the kernel OOM-killing in-flight metered calls. */}}
- name: GOMEMLIMIT
  value: {{ . | quote }}
{{- end }}
- name: AIPLEX_DRAIN_TIMEOUT
  value: {{ include "aiplex.api.drainTimeout" . | quote }}
{{- /* Load shedding in lanes (docs/high-availability.md#load-shedding). The
       API owns the defaults: a key that is not set is not passed. The
       ranges of the numbers are in values.schema.json. */}}
{{- $conc := .Values.api.concurrency | default dict }}
{{- if not (kindIs "map" $conc) }}{{ fail "api.concurrency must be a map with maxInFlight, maxQueued, adminMaxInFlight, adminMaxQueued and queueTimeout" }}{{ end }}
{{- with $conc.queueTimeout }}
{{- $timeoutMs := mul (int64 (regexFind "^[0-9]+" .)) (ternary 1 (ternary 60000 1000 (hasSuffix "m" .)) (hasSuffix "ms" .)) }}
{{- if or (lt $timeoutMs 1) (gt $timeoutMs 60000) }}{{ fail "api.concurrency.queueTimeout must be more than 0 and at most 60s" }}{{ end }}
{{- end }}
{{- range $key, $name := dict "maxInFlight" "AIPLEX_MAX_IN_FLIGHT" "maxQueued" "AIPLEX_MAX_QUEUED" "adminMaxInFlight" "AIPLEX_ADMIN_MAX_IN_FLIGHT" "adminMaxQueued" "AIPLEX_ADMIN_MAX_QUEUED" "queueTimeout" "AIPLEX_QUEUE_TIMEOUT" }}
{{- if hasKey $env $name }}{{ fail (printf "set api.concurrency.%s, not api.env.%s" $key $name) }}{{ end }}
{{- if hasKey $conc $key }}
- name: {{ $name }}
  value: {{ include "aiplex.envValue" (get $conc $key) | quote }}
{{- end }}
{{- end }}
{{- if $anvil }}
- name: AIPLEX_CONNECTIONS_FILE
  value: {{ include "aiplex.anvil.dir" . }}/connections.json
{{- end }}
{{- with .Values.global.projectId }}
- name: GCP_PROJECT
  value: {{ . | quote }}
{{- end }}
{{- /* Empty URLs suppress the server's in-cluster DNS defaults when Ory is disabled. */}}
- name: HYDRA_ADMIN_URL
  value: {{ ternary (printf "http://%s-hydra-admin:4445" .Release.Name) "" .Values.hydra.enabled | quote }}
- name: HYDRA_PUBLIC_URL
  value: {{ ternary (printf "http://%s-hydra-public:4444" .Release.Name) "" .Values.hydra.enabled | quote }}
- name: KRATOS_ADMIN_URL
  value: {{ ternary (printf "http://%s-kratos-admin:4434" .Release.Name) "" .Values.kratos.enabled | quote }}
- name: KRATOS_PUBLIC_URL
  value: {{ ternary (printf "http://%s-kratos-public:4433" .Release.Name) "" .Values.kratos.enabled | quote }}
- name: TRUST_DOMAIN
  value: {{ .Values.global.trustDomain | quote }}
- name: LOG_LEVEL
  value: "info"
- name: LOG_FORMAT
  value: "json"
{{- with (.Values.api.rollout | default dict).policyHandover }}
- name: AIPLEX_QUOTA_POLICY_HANDOVER
  value: {{ . | quote }}
{{- end }}
{{- with .Values.api.storage }}
{{- if .backend }}
- name: AIPLEX_STORAGE_BACKEND
  value: {{ .backend | quote }}
{{- end }}
{{- if .sqlitePath }}
- name: AIPLEX_SQLITE_PATH
  value: {{ .sqlitePath | quote }}
{{- end }}
{{- /* The portable chart defaults to a PostgreSQL Secret. Firestore needs no DSN. */}}
{{- if and (ne .backend "firestore") .databaseUrlSecret .databaseUrlSecret.name }}
- name: AIPLEX_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ .databaseUrlSecret.name | quote }}
      key: {{ .databaseUrlSecret.key | default "url" | quote }}
{{- end }}
{{- end }}
{{- with (.Values.api.storage | default dict).pool }}
{{- /* The API owns these defaults too: a key that is not set, or empty, is
       not passed. The checks below count it with the API's default. */}}
{{- $pool := . }}
{{- $open := ternary (int .maxOpenConns) 25 (hasKey . "maxOpenConns") }}
{{- $idle := ternary (int .maxIdleConns) 10 (hasKey . "maxIdleConns") }}
{{- if or (lt $open 1) (lt $idle 0) (gt $idle $open) }}{{ fail "api.storage.pool needs maxOpenConns >= 1 and 0 <= maxIdleConns <= maxOpenConns" }}{{ end }}
{{- with .serverMaxConnections }}
{{- $scale := $.Values.api.autoscaling | default dict }}
{{- $peak := int (ternary ($scale.maxReplicas | default 1) ($.Values.api.replicas | default 1) (eq $scale.enabled true)) }}
{{- if gt (mul $peak $open 10) (mul (int .) 8) }}
{{- fail (printf "api.storage.pool: %d replicas × %d connections exceeds 80%% of serverMaxConnections (%d); lower maxOpenConns, add a pooler, or raise the server limit" $peak $open (int .)) }}
{{- end }}
{{- end }}
{{- range $key, $name := dict "maxOpenConns" "AIPLEX_DB_MAX_OPEN_CONNS" "maxIdleConns" "AIPLEX_DB_MAX_IDLE_CONNS" "connMaxLifetime" "AIPLEX_DB_CONN_MAX_LIFETIME" "connMaxIdleTime" "AIPLEX_DB_CONN_MAX_IDLE_TIME" }}
{{- if hasKey $env $name }}{{ fail (printf "set api.storage.pool.%s, not api.env.%s" $key $name) }}{{ end }}
{{- if ne (toString (get $pool $key)) "" }}
- name: {{ $name }}
  value: {{ include "aiplex.envValue" (get $pool $key) | quote }}
{{- end }}
{{- end }}
{{- end }}
{{- if .Values.api.requireAccessPoint }}
- name: AIPLEX_REQUIRE_ACCESS_POINT
  value: "true"
{{- end }}
{{- if .Values.api.requireRegisteredTenant }}
- name: AIPLEX_REQUIRE_REGISTERED_TENANT
  value: "true"
{{- end }}
{{- with .Values.api.iap }}
{{- if and .required (not .enabled) }}
{{- fail "api.iap.required requires api.iap.enabled" }}
{{- end }}
{{- if .enabled }}
{{- $_ := required "api.iap.audience is required when api.iap.enabled" .audience }}
- name: AIPLEX_IAP_ENABLED
  value: "true"
- name: AIPLEX_IAP_AUDIENCE
  value: {{ .audience | quote }}
{{- if .required }}
- name: AIPLEX_IAP_REQUIRED
  value: "true"
{{- end }}
{{- if .accessLevels }}
- name: AIPLEX_IAP_ACCESS_LEVELS
  value: {{ join "," .accessLevels | quote }}
{{- end }}
{{- end }}
{{- end }}
- name: GATEWAY_NAME
  value: "aiplex-gateway"
{{- if .Values.otel.enabled }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .Values.otel.endpoint | default (printf "http://otel-collector.%s:4318" (include "aiplex.namespace" .)) | quote }}
- name: OTEL_EXPORTER_OTLP_PROTOCOL
  value: {{ .Values.otel.protocol | default "http/protobuf" | quote }}
- name: OTEL_SERVICE_NAME
  value: "aiplex-api"
{{- if not (hasKey $env "OTEL_RESOURCE_ATTRIBUTES") }}
{{- /* One identity per pod: without service.instance.id every replica would
       write the same Cloud Monitoring time series (generic_task task_id). */}}
- name: AIPLEX_POD_NAME
  valueFrom:
    fieldRef:
      fieldPath: metadata.name
- name: OTEL_RESOURCE_ATTRIBUTES
  value: "service.instance.id=$(AIPLEX_POD_NAME)"
{{- end }}
{{- end }}
- name: AIPLEX_TRACE_PROPAGATE_UPSTREAM
  value: {{ ternary "true" "false" (ne .Values.otel.propagateUpstream false) | quote }}
{{- with .Values.api.metricsTokenSecret }}
{{- if .name }}
- name: AIPLEX_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .name | quote }}
      key: {{ .key | default "token" | quote }}
{{- end }}
{{- end }}
{{- with .Values.denialIngest.tokenSecret }}
{{- if .name }}
- name: AIPLEX_DENIAL_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .name | quote }}
      key: {{ .key | default "token" | quote }}
{{- end }}
{{- end }}
{{- with .Values.api.authHookTokenSecret }}
{{- if .name }}
- name: AUTH_HOOK_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .name | quote }}
      key: {{ .key | default "token" | quote }}
{{- end }}
{{- end }}
{{- with .Values.usage }}
{{- with .traceUrlTemplate }}
- name: AIPLEX_TRACE_URL_TEMPLATE
  value: {{ . | quote }}
{{- end }}
- name: AIPLEX_FEEDBACK_COMMENTS
  value: {{ ternary "true" "false" (eq .feedbackComments true) | quote }}
{{- with .tagKeysAllowed }}
- name: AIPLEX_TAG_KEYS_ALLOWED
  value: {{ join "," . | quote }}
{{- end }}
{{- with .tagMaxValues }}
- name: AIPLEX_TAG_MAX_VALUES
  value: {{ include "aiplex.envValue" . | quote }}
{{- end }}
{{- with .otlp }}
{{- with .maxRecordsPerRequest }}
- name: AIPLEX_OTLP_MAX_RECORDS_PER_REQUEST
  value: {{ include "aiplex.envValue" . | quote }}
{{- end }}
{{- with .maxBodyBytes }}
- name: AIPLEX_OTLP_MAX_BODY_BYTES
  value: {{ include "aiplex.envValue" . | quote }}
{{- end }}
{{- with .requestsPerSecond }}
- name: AIPLEX_OTLP_REQUESTS_PER_SECOND
  value: {{ include "aiplex.envValue" . | quote }}
{{- end }}
{{- with .recordsPerSecond }}
- name: AIPLEX_OTLP_RECORDS_PER_SECOND
  value: {{ include "aiplex.envValue" . | quote }}
{{- end }}
- name: AIPLEX_OTLP_FORWARD
  value: {{ ternary "true" "false" (eq .forward true) | quote }}
{{- end }}
{{- end }}
{{- end }}
