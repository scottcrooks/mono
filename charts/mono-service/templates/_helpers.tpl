{{- define "mono-service.labels" -}}
app.kubernetes.io/name: {{ .Values.service.name | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}
{{- define "mono-service.fullname" -}}
{{- $base := printf "%s-%s" .Release.Name .Values.service.name -}}
{{- if le (len $base) 63 -}}{{ $base | trimSuffix "-" }}{{- else -}}{{ printf "%.50s-%s" $base (sha256sum $base | trunc 12) | trimSuffix "-" }}{{- end -}}
{{- end -}}
{{- define "mono-service.validate" -}}
{{- if not (kindIs "string" .Values.service.name) -}}{{ fail "service.name must be a nonempty DNS label" }}{{- end -}}
{{- $name := .Values.service.name -}}
{{- if or (eq (trim $name) "") (gt (len $name) 63) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $name)) -}}{{ fail "service.name must be a nonempty DNS label of at most 63 characters" }}{{- end -}}
{{- if or (not (kindIs "string" .Values.image)) (eq (trim .Values.image) "") -}}{{ fail "image must be a nonempty string" }}{{- end -}}
{{- end -}}
