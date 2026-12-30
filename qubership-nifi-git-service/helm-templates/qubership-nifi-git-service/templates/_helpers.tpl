{{- define "qubership-nifi-git-service.selectorLabels" -}}
app.kubernetes.io/name: '{{ .Values.SERVICE_NAME }}'
app.kubernetes.io/instance: '{{ .Release.Name }}'
{{- end -}}

{{- define "qubership-nifi-git-service.rolloutValue" -}}
{{- if kindIs "string" . -}}
{{- $digits := trimSuffix "%" . -}}
{{- if or (gt (len $digits) 10) (gt (int64 $digits) 2147483647) -}}
{{- fail "Deployment rollout quantity must be between 0 and 2147483647" -}}
{{- end -}}
{{- if hasSuffix "%" . -}}
'{{ . }}'
{{- else -}}
{{- int64 . -}}
{{- end -}}
{{- else -}}
{{- int64 . -}}
{{- end -}}
{{- end -}}

{{- define "qubership-nifi-git-service.labels" -}}
{{ include "qubership-nifi-git-service.selectorLabels" . }}
app.kubernetes.io/version: '{{ .Values.ARTIFACT_DESCRIPTOR_VERSION }}'
app.kubernetes.io/component: "microservice"
app.kubernetes.io/part-of: '{{ .Values.APPLICATION_NAME }}'
app.kubernetes.io/managed-by: '{{ .Values.MANAGED_BY }}'
app.kubernetes.io/technology: "go"
{{- end -}}
