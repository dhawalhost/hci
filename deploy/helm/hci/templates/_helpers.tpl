{{- define "hci.labels" -}}
app.kubernetes.io/name: hci
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "hci.selector" -}}
app.kubernetes.io/name: hci
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- /* Settings that let a database which suspends when idle (Neon) sleep:
       processes tell the worker about new work, and readiness skips the database. */ -}}
{{- define "hci.sleepEnv" -}}
{{- if .Values.worker.wake }}
- {name: HCI_WORKER_WAKE_URL, value: {{ printf "http://%s-worker:%d/wake" .Release.Name (int .Values.worker.wakePort) | quote }}}
{{- end }}
{{- if not .Values.database.readinessChecksDb }}
- {name: HCI_READY_CHECK_DB, value: "0"}
{{- end }}
{{- end -}}

{{- define "hci.image" -}}
{{ .Values.image.repository }}:{{ required "image.tag is required" .Values.image.tag }}
{{- end -}}

{{/* Settings shared by every container: no privileges, read-only disk. */}}
{{- define "hci.podSecurity" -}}
automountServiceAccountToken: false
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  seccompProfile:
    type: RuntimeDefault
{{- with .Values.image.pullSecret }}
imagePullSecrets:
  - name: {{ . }}
{{- end }}
{{- end -}}

{{- define "hci.containerSecurity" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities:
    drop: ["ALL"]
{{- end -}}

{{- define "hci.blogEnabled" -}}
{{- if and .Values.blog.workspaceId .Values.blog.destinationId }}true{{ end -}}
{{- end -}}
