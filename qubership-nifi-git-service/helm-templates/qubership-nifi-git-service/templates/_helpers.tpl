{{- define "qubership-nifi-git-service.selectorLabels" -}}
app.kubernetes.io/name: {{ .Values.SERVICE_NAME | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{- define "qubership-nifi-git-service.probeValue" -}}
{{- $value := index . 0 -}}
{{- if or (eq $value nil) (eq (int $value) -1) -}}
{{- index . 1 -}}
{{- else -}}
{{- int64 $value -}}
{{- end -}}
{{- end -}}

{{- define "qubership-nifi-git-service.rolloutValue" -}}
{{- if kindIs "string" . -}}
{{- $digits := trimSuffix "%" . -}}
{{- if or (gt (len $digits) 10) (gt (int64 $digits) 2147483647) -}}
{{- fail "Deployment rollout quantity must be between 0 and 2147483647" -}}
{{- end -}}
{{- if hasSuffix "%" . -}}
{{- . | quote -}}
{{- else -}}
{{- int64 . -}}
{{- end -}}
{{- else -}}
{{- int64 . -}}
{{- end -}}
{{- end -}}

{{- define "qubership-nifi-git-service.labels" -}}
{{ include "qubership-nifi-git-service.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/component: "microservice"
app.kubernetes.io/part-of: "qubership-nifi"
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
app.kubernetes.io/technology: "go"
{{- end -}}

{{- define "qubership-nifi-git-service.secretEnv" -}}
- name: GIT_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .Values.GIT_TOKEN_SECRET_NAME | quote }}
      key: {{ .Values.GIT_TOKEN_SECRET_KEY | quote }}
      optional: false
- name: SERVICE_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .Values.SERVICE_TOKEN_SECRET_NAME | quote }}
      key: {{ .Values.SERVICE_TOKEN_SECRET_KEY | quote }}
      optional: false
{{- end -}}

{{- define "qubership-nifi-git-service.toMillicores" -}}
{{- $quantity := toString . -}}
{{- $suffix := regexFind "[A-Za-z]+$" $quantity -}}
{{- $factors := dict
  "" 1000 "n" 0.000001 "u" 0.001 "m" 1
  "k" 1e6 "M" 1e9 "G" 1e12 "T" 1e15 "P" 1e18 "E" 1e21
  "Ki" 1024000 "Mi" 1048576000 "Gi" 1073741824000
  "Ti" 1099511627776000 "Pi" 1.125899906842624e18 "Ei" 1.152921504606847e21 -}}
{{- $millicores := mulf (float64 (trimSuffix $suffix $quantity)) (get $factors $suffix) -}}
{{- if or (lt $millicores 1.0) (ge $millicores 9.223372036854776e18) -}}
{{- fail "CPU quantity must be at least one millicore and within the Kubernetes quantity range" -}}
{{- end -}}
{{- $millicores -}}
{{- end -}}

{{- define "qubership-nifi-git-service.scalingBehavior" -}}
{{- $values := index . 0 -}}
{{- $prefix := printf "HPA_SCALING_%s_" (index . 1) -}}
{{- $podsPeriod := int64 (index $values (printf "%sPODS_PERIOD_SECONDS" $prefix)) -}}
{{- $percentPeriod := int64 (index $values (printf "%sPERCENT_PERIOD_SECONDS" $prefix)) -}}
stabilizationWindowSeconds: {{ index $values (printf "%sSTABILIZATION_WINDOW_SECONDS" $prefix) | int64 }}
selectPolicy: {{ index $values (printf "%sSELECT_POLICY" $prefix) }}
{{- if or (gt $podsPeriod 0) (gt $percentPeriod 0) }}
policies:
  {{- if gt $percentPeriod 0 }}
  - type: Percent
    value: {{ index $values (printf "%sPERCENT_VALUE" $prefix) | int64 }}
    periodSeconds: {{ $percentPeriod }}
  {{- end }}
  {{- if gt $podsPeriod 0 }}
  - type: Pods
    value: {{ index $values (printf "%sPODS_VALUE" $prefix) | int64 }}
    periodSeconds: {{ $podsPeriod }}
  {{- end }}
{{- end }}
{{- end -}}
