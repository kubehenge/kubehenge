{{- $level := "baseline" }}
{{- with .podSecurity }}{{ with .admission }}{{ $level = . }}{{ end }}{{ end }}
{{- if .cis }}{{ $level = "restricted" }}{{ end }}
{{- $defaults := dict
  "enforce" $level "enforce-version" "latest"
  "audit" "restricted" "audit-version" "latest"
  "warn" "restricted" "warn-version" "latest" }}
{{- $podSecurity := dict
  "apiVersion" "pod-security.admission.config.k8s.io/v1" "kind" "PodSecurityConfiguration"
  "defaults" $defaults "exemptions" (dict "namespaces" $exempt) }}
{{- $eventRateLimit := dict
  "apiVersion" "eventratelimit.admission.k8s.io/v1alpha1" "kind" "Configuration"
  "limits" (list
    (dict "type" "Server" "qps" 500 "burst" 2000)
    (dict "type" "Namespace" "qps" 50 "burst" 500 "cacheSize" 4096)) }}
{{- $plugins := list
  (dict "name" "PodSecurity" "configuration" $podSecurity)
  (dict "name" "EventRateLimit" "configuration" $eventRateLimit) }}
{{- if $talos }}
{{- $docs := list }}
{{- range $plugins }}
{{- $docs = append $docs (dict "apiVersion" "v1alpha1" "kind" "KubeAdmissionControlConfig" "name" .name "configuration" .configuration | toJson) }}
{{- end }}
{{ join "\n---\n" $docs | toJson }}
{{- else }}
owner: root:root
permissions: "0600"
content: {{ dict "apiVersion" "apiserver.config.k8s.io/v1" "kind" "AdmissionConfiguration" "plugins" $plugins | toJson | toJson }}
{{- end }}
