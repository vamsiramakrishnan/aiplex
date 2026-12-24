{{/*
Common labels
*/}}
{{- define "aiplex.labels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: aiplex
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end }}

{{/*
Image reference. Call with (dict "image" <values map> "repository" <default>
"tag" <default> "field" <values path for errors>). The map takes repository,
tag and digest. With digest set the reference is repository@digest and the tag
is ignored, so the image cannot change under a moved tag.
*/}}
{{- define "aiplex.imageRef" -}}
{{- $image := .image | default dict -}}
{{- if not (kindIs "map" $image) }}{{ fail (printf "%s must be a map with repository, tag and digest" .field) }}{{ end -}}
{{- $repo := toString ($image.repository | default .repository) -}}
{{- if not (regexMatch "^[^@[:space:]]+$" $repo) }}{{ fail (printf "%s.repository must be an image repository without a tag or digest" .field) }}{{ end -}}
{{- $digest := toString ($image.digest | default "") -}}
{{- if $digest -}}
{{- if not (regexMatch "^sha256:[a-f0-9]{64}$" $digest) }}{{ fail (printf "%s.digest must be sha256: followed by 64 lowercase hex characters" .field) }}{{ end -}}
{{ $repo }}@{{ $digest }}
{{- else -}}
{{- $tag := toString ($image.tag | default .tag) -}}
{{- if not (regexMatch "^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$" $tag) }}{{ fail (printf "%s.tag (or %s.digest) must be a valid image tag" .field .field) }}{{ end -}}
{{ $repo }}:{{ $tag }}
{{- end -}}
{{- end }}

{{/*
API image
*/}}
{{- define "aiplex.api.image" -}}
{{- include "aiplex.imageRef" (dict "image" .Values.api.image "repository" (printf "%s/aiplex-api" .Values.global.registry) "tag" .Chart.AppVersion "field" "api.image") -}}
{{- end }}

{{/*
Console image
*/}}
{{- define "aiplex.console.image" -}}
{{- include "aiplex.imageRef" (dict "image" .Values.console.image "repository" (printf "%s/aiplex-console" .Values.global.registry) "tag" .Chart.AppVersion "field" "console.image") -}}
{{- end }}

{{/*
Optional HorizontalPodAutoscaler for a supporting Deployment (OPA, aiplex-authz).
Call with (dict "root" $ "name" <Deployment> "container" <container> "field"
<values path> "autoscaling" <map> "resources" <map>). Scales on the
container's CPU only, so an injected mesh proxy does not decide capacity.
*/}}
{{- define "aiplex.componentHPA" -}}
{{- $hpa := .autoscaling -}}
{{- $field := .field -}}
{{- if or (not (regexMatch "^[1-9][0-9]*$" (toString $hpa.minReplicas))) (lt (int $hpa.minReplicas) 2) }}
{{- fail (printf "%s.minReplicas must be an integer of at least 2: the component fails closed, so one pod is an outage during a disruption" $field) }}
{{- end }}
{{- if or (not (regexMatch "^[1-9][0-9]*$" (toString $hpa.maxReplicas))) (lt (int $hpa.maxReplicas) (int $hpa.minReplicas)) }}
{{- fail (printf "%s.maxReplicas must be an integer at least as large as minReplicas" $field) }}
{{- end }}
{{- if not (regexMatch "^[1-9][0-9]*$" (toString $hpa.targetCPUUtilizationPercentage)) }}
{{- fail (printf "%s.targetCPUUtilizationPercentage must be a positive integer" $field) }}
{{- end }}
{{- if not (regexMatch "^[+]?[0.]*[1-9]" (toString (((.resources | default dict).requests | default dict).cpu))) }}
{{- fail (printf "%s needs a positive CPU request (resources.requests.cpu)" $field) }}
{{- end }}
{{- $behavior := $hpa.behavior | default dict }}
{{- if not (kindIs "map" $behavior) }}{{ fail (printf "%s.behavior must be an autoscaling/v2 HorizontalPodAutoscalerBehavior" $field) }}{{ end }}
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: {{ .name }}-hpa
  namespace: {{ include "aiplex.namespace" .root }}
  labels:
    {{- include "aiplex.labels" .root | nindent 4 }}
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: {{ .name }}
  minReplicas: {{ $hpa.minReplicas }}
  maxReplicas: {{ $hpa.maxReplicas }}
  metrics:
  - type: ContainerResource
    containerResource:
      name: cpu
      container: {{ .container }}
      target:
        type: Utilization
        averageUtilization: {{ $hpa.targetCPUUtilizationPercentage }}
  behavior:
    {{- with $behavior.scaleUp }}
    scaleUp:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    scaleDown:
      {{- if $behavior.scaleDown }}
      {{- toYaml $behavior.scaleDown | nindent 6 }}
      {{- else }}
      stabilizationWindowSeconds: 300
      policies:
      - type: Pods
        value: 1
        periodSeconds: 120
      {{- end }}
{{- end }}

{{/*
Availability settings shared by the supporting Deployments: zone and host
spread (soft) for the pods named by .name. Call with (dict "name" <app name>).
*/}}
{{- define "aiplex.softSpread" -}}
topologySpreadConstraints:
{{- range $key := list "topology.kubernetes.io/zone" "kubernetes.io/hostname" }}
- maxSkew: 1
  topologyKey: {{ $key }}
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels:
      app.kubernetes.io/name: {{ $.name }}
{{- end }}
{{- end }}

{{/*
A disruption budget of one pod for the Deployment named by .name. Call with
(dict "root" $ "name" <app name>).
*/}}
{{- define "aiplex.componentPDB" -}}
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ .name }}-pdb
  namespace: {{ include "aiplex.namespace" .root }}
  labels:
    {{- include "aiplex.labels" .root | nindent 4 }}
spec:
  maxUnavailable: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: {{ .name }}
{{- end }}

{{/*
Replica plan of a supporting Deployment: "autoscaled", or the validated fixed
replica count. Call with (dict "replicas" <value> "autoscaling" <map> "field" <path>).
*/}}
{{- define "aiplex.componentReplicas" -}}
{{- $hpa := .autoscaling | default dict -}}
{{- if not (kindIs "bool" ($hpa.enabled | default false)) }}{{ fail (printf "%s.autoscaling.enabled must be a boolean" .field) }}{{ end -}}
{{- if $hpa.enabled -}}
autoscaled
{{- else -}}
{{- if not (regexMatch "^[1-9][0-9]*$" (toString .replicas)) }}{{ fail (printf "%s.replicas must be a positive integer" .field) }}{{ end -}}
{{ int .replicas }}
{{- end -}}
{{- end }}

{{/*
How long the API lets running requests finish after SIGTERM.
*/}}
{{- define "aiplex.api.drainTimeout" -}}
{{- .Values.api.drainTimeout | default "25s" -}}
{{- end }}

{{/*
The value of an environment variable. Helm reads numbers from a values file as
floats, and prints a float of 1000000 or more as 1e+06, which the API refuses.
*/}}
{{- define "aiplex.envValue" -}}
{{- if and (kindIs "float64" .) (eq (floor .) .) }}{{ int64 . }}{{ else }}{{ . }}{{ end -}}
{{- end }}

{{/*
Namespace
*/}}
{{- define "aiplex.namespace" -}}
aiplex-system
{{- end }}
