{{- define "aduana.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "aduana.fullname" -}}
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

{{- define "aduana.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "aduana.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* Selector labels for one component: include "aduana.selectorLabels" (list . "backend") */}}
{{- define "aduana.selectorLabels" -}}
{{- $root := index . 0 -}}
app.kubernetes.io/name: {{ include "aduana.name" $root }}
app.kubernetes.io/instance: {{ $root.Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{- define "aduana.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "aduana.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* The operator's Secret. The chart takes no secret values, and never prints one it was given. */}}
{{- define "aduana.secretName" -}}
{{- $s := .Values.secrets | default dict }}
{{- range $key, $value := omit $s "existingSecret" }}
{{- if $value }}
{{- fail (printf "\n\nsecrets.%s isn't supported: the chart takes no secret values. Put them in a Secret, set secrets.existingSecret to its name, and remove secrets.%s from your values.\nUpgrading an install that has them in its values? Follow \"Move secrets out of your values\" first, to keep your master key:\n  https://docs.aduana.dev/operator/deployment/helm/#move-secrets-out-of-your-values\n" $key $key) }}
{{- end }}
{{- end }}
{{- if not $s.existingSecret }}
{{- fail (printf "\n\nsecrets.existingSecret is required: the name of a Secret in the namespace %s with the keys ADUANA_MASTER_KEY, ADUANA_DATABASE_URL, ADUANA_MIGRATE_DATABASE_URL%s and, if your identity provider gave you one, ADUANA_OIDC_CLIENT_SECRET.\nTo create it from a file of KEY=value lines:\n  kubectl -n %s create secret generic aduana-secrets --from-env-file=aduana-secrets.env\nSee https://docs.aduana.dev/operator/deployment/helm/#install\n" .Release.Namespace (.Values.config.scanning.enabled | ternary ", ADUANA_TRIVY_SERVER_TOKEN" "") .Release.Namespace) }}
{{- end }}
{{- $s.existingSecret }}
{{- end }}

{{/*
Checks the Secret in the cluster, when Helm can see it (not in helm template or a client-side
dry run). Earlier charts created a Secret named after the release. This one doesn't, so Helm
would delete it during the upgrade, and the master key with it, unless it's marked to be kept.
*/}}
{{- define "aduana.checkSecret" -}}
{{- $name := include "aduana.secretName" . }}
{{- $ns := .Release.Namespace }}
{{- /* The old chart's Secret, even when existingSecret names another one: it may hold the only copy of the key. */}}
{{- range $old := list (include "aduana.fullname" .) $name | uniq }}
{{- with lookup "v1" "Secret" $ns $old }}
{{- $notes := .metadata.annotations | default dict }}
{{- if and (eq (get $notes "meta.helm.sh/release-name") $.Release.Name) (ne (get $notes "helm.sh/resource-policy") "keep") }}
{{- fail (printf "\n\nThe Secret %s was created by an earlier version of this chart, and Helm would delete it, with your master key, during this upgrade. Tell Helm to keep it, then try again:\n  kubectl -n %s annotate secret %s helm.sh/resource-policy=keep\n" $old $ns $old) }}
{{- end }}
{{- end }}
{{- end }}
{{- with lookup "v1" "Secret" $ns $name }}
{{- if and $.Values.config.scanning.enabled (not (get (.data | default dict) "ADUANA_TRIVY_SERVER_TOKEN")) }}
{{- fail (printf "\n\nThe Secret %s has no ADUANA_TRIVY_SERVER_TOKEN. Without it, anything in the cluster could use the Trivy server. Add the key, with a value from: openssl rand -hex 32\n" $name) }}
{{- end }}
{{- end }}
{{- end }}

{{- define "aduana.publicUrl" -}}
{{- required "publicUrl is required, such as https://aduana.example.com" .Values.publicUrl | trimSuffix "/" }}
{{- end }}

{{/* publicUrl's host name, without a port. */}}
{{- define "aduana.host" -}}
{{- regexReplaceAll ":[0-9]+$" (urlParse (include "aduana.publicUrl" .)).host "" }}
{{- end }}

{{/* image reference: include "aduana.image" (list . .Values.backend.image) */}}
{{- define "aduana.image" -}}
{{- $root := index . 0 -}}
{{- $img := index . 1 -}}
{{- $repo := $img.repository }}
{{- with $root.Values.imageRegistry }}{{ $repo = printf "%s/%s" (trimSuffix "/" .) $repo }}{{ end }}
{{- printf "%s:%s" $repo (default $root.Chart.AppVersion $img.tag) }}
{{- end }}

{{/* How many proxies add to X-Forwarded-For: the web pods, and the Ingress or Gateway in front. */}}
{{- define "aduana.trustedProxyCount" -}}
{{- $count := .Values.config.trustedProxyCount }}
{{- if or (kindIs "invalid" $count) (eq (toString $count) "") }}
{{- $count = or .Values.ingress.enabled .Values.httpRoute.enabled | ternary 2 1 }}
{{- end }}
{{- $count }}
{{- end }}

{{/*
Egress rule for DNS. To any address, as it may be a node-local cache rather than a pod.
OpenShift's DNS pods listen on 5353.
*/}}
{{- define "aduana.dnsEgress" -}}
- ports:
    - {port: 53, protocol: UDP}
    - {port: 53, protocol: TCP}
    - {port: 5353, protocol: UDP}
    - {port: 5353, protocol: TCP}
{{- end }}
