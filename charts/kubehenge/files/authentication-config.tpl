{{- $jwt := list }}
{{- range .oidc }}
{{- $issuer := dict "url" .issuerURL "audiences" (list .clientID) }}
{{- if .certificateAuthority }}
{{- $_ := set $issuer "certificateAuthority" .certificateAuthority }}
{{- end }}
{{- $userPrefix := "oidc:" }}
{{- if hasKey . "usernamePrefix" }}{{ $userPrefix = .usernamePrefix }}{{ end }}
{{- $groupPrefix := "oidc:" }}
{{- if hasKey . "groupsPrefix" }}{{ $groupPrefix = .groupsPrefix }}{{ end }}
{{- $claims := dict
  "username" (dict "claim" (default "email" .usernameClaim) "prefix" $userPrefix)
  "groups" (dict "claim" (default "groups" .groupsClaim) "prefix" $groupPrefix) }}
{{- $rules := list
  (dict "expression" "!user.username.startsWith('system:')" "message" "user names starting with system: are refused")
  (dict "expression" "user.groups.all(group, !group.startsWith('system:'))" "message" "groups starting with system: are refused") }}
{{- $jwt = append $jwt (dict "issuer" $issuer "claimMappings" $claims "userValidationRules" $rules) }}
{{- end }}
{{- $config := dict "apiVersion" "apiserver.config.k8s.io/v1" "kind" "AuthenticationConfiguration" "jwt" $jwt }}
{{- if $anonymous }}
{{- $paths := list "/livez" "/readyz" "/healthz" }}
{{- if not $talos }}{{ $paths = append $paths "/api/v1/namespaces/kube-public/configmaps/cluster-info" }}{{ end }}
{{- $conditions := list }}
{{- range $paths }}{{ $conditions = append $conditions (dict "path" .) }}{{ end }}
{{- $_ := set $config "anonymous" (dict "enabled" true "conditions" $conditions) }}
{{- end }}
{{- if $talos }}
{{ dict "apiVersion" "v1alpha1" "kind" "KubeAuthenticationConfig" "configuration" (omit $config "apiVersion" "kind") | toJson | toJson }}
{{- else }}
owner: root:root
permissions: "0600"
content: {{ $config | toJson | toJson }}
{{- end }}
