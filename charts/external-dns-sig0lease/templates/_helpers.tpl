{{- define "external-dns-sig0lease.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
"embedded" or "external", after checking the settings that have no default.
*/}}
{{- define "external-dns-sig0lease.mode" -}}
{{- $set := dict }}
{{- range (index .Values "external-dns").provider.webhook.env }}
{{- $_ := set $set .name true }}
{{- end }}
{{- $where := "external-dns.provider.webhook.env" }}
{{- if not (hasKey $set "SIG0LEASE_ZONES") }}
{{- fail (printf "set SIG0LEASE_ZONES in %s: the zones to publish in" $where) }}
{{- end }}
{{- if and (hasKey $set "SIG0LEASE_UPSTREAM") (hasKey $set "SIG0LEASE_SERVER") }}
{{- fail (printf "set only one of SIG0LEASE_UPSTREAM and SIG0LEASE_SERVER in %s" $where) }}
{{- else if hasKey $set "SIG0LEASE_UPSTREAM" -}}
embedded
{{- else if hasKey $set "SIG0LEASE_SERVER" -}}
external
{{- else }}
{{- fail (printf "set SIG0LEASE_UPSTREAM in %s: the host:port of the DNS server to update (or SIG0LEASE_SERVER for a sig0lease proxy)" $where) }}
{{- end }}
{{- end }}
