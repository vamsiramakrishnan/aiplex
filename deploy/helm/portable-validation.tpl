{{- if (.Values.namespaces | default dict).systemOnly }}
{{- $env := .Values.api.env | default dict }}
{{- /* The API expects a verified identity even for a private ClusterIP. */}}
{{- if and (not $env.AIPLEX_IDENTITY_PROVIDERS_FILE) (not .Values.api.iap.enabled) }}
{{- range $key := list "JWT_ISSUER" "JWT_AUDIENCE" "JWT_JWKS_URL" }}
{{- if not (get $env $key | default "" | trim) }}
{{- fail (printf "Set api.env.%s or mount an AIPLEX_IDENTITY_PROVIDERS_FILE before installing the API" $key) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
