locals {
  proxy_enabled = nonsensitive(var.proxy.url != "")
  proxy_has_ca  = nonsensitive(var.proxy.ca_bundle != "")

  outbound_ca        = join("\n", compact([var.site_ca, local.proxy_has_ca ? nonsensitive(var.proxy.ca_bundle) : ""]))
  outbound_has_ca    = local.outbound_ca != ""
  outbound_secret_on = local.proxy_enabled || local.outbound_has_ca

  # The providers chart keys secrets by name alone, so the Add-on Provider for Helm gets its own name.
  proxy_secret_name       = "kubehenge-proxy"
  proxy_addon_secret_name = "kubehenge-proxy-addon"
  proxy_secrets = {
    (local.proxy_secret_name)       = local.kubehenge_namespace
    (local.proxy_addon_secret_name) = one([for p in local.providers : p.namespace if p.kind == "AddonProvider"])
  }
  proxy_ca_path = "/etc/kubehenge/proxy/ca.crt"

  proxy_chart = { for k, v in {
    secret   = local.proxy_secret_name
    ca       = local.outbound_has_ca
    caSecret = local.proxy_secret_name
    } : k => v if k == "secret" ? local.proxy_enabled : k == "ca" ? local.outbound_secret_on : local.outbound_has_ca && !local.proxy_enabled
  }

  cluster_proxy_url = local.proxy_enabled && nonsensitive(can(regex("^https?://([A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?|\\[[0-9A-Fa-f:]+\\])(:[0-9]{1,5})?/?$", var.proxy.url))) ? nonsensitive(var.proxy.url) : ""
  proxy_cluster_default = local.cluster_proxy_url == "" ? {} : {
    clusterDefault = {
      url      = local.cluster_proxy_url
      noProxy  = [for e in split(",", nonsensitive(var.proxy.no_proxy)) : trimspace(e) if can(regex("^[A-Za-z0-9._*:/\\[\\]-]+$", trimspace(e)))]
      caBundle = join("", [for c in regexall("-----BEGIN CERTIFICATE-----[A-Za-z0-9+/=\\s]+-----END CERTIFICATE-----", replace(nonsensitive(var.proxy.ca_bundle), "\r", "")) : "${c}\n"])
    }
  }

  addon_namespace = one([for p in local.providers : p.namespace if p.kind == "AddonProvider"])
  addon_ca        = join("\n", compact([local.outbound_ca, var.chart_repositories.ca_bundle]))
  addon_has_ca    = local.addon_ca != ""
  addon_secret_on = local.proxy_enabled || local.addon_has_ca
  addon_secret_plain = merge(
    local.proxy_enabled ? { NO_PROXY = nonsensitive(var.proxy.no_proxy), no_proxy = nonsensitive(var.proxy.no_proxy) } : {},
    local.addon_has_ca ? { "ca.crt" = local.addon_ca } : {},
  )

  proxy_secret_encoded = local.proxy_enabled ? {
    for k, v in {
      HTTP_PROXY  = var.proxy.url
      HTTPS_PROXY = var.proxy.url
      http_proxy  = var.proxy.url
      https_proxy = var.proxy.url
    } : k => base64encode(v)
  } : {}
  proxy_secret_plain = merge(
    local.proxy_enabled ? {
      NO_PROXY = nonsensitive(var.proxy.no_proxy)
      no_proxy = nonsensitive(var.proxy.no_proxy)
    } : {},
    local.outbound_has_ca ? { "ca.crt" = local.outbound_ca } : {},
  )

  trusted_ca_annotation = "kubehenge.dev/trusted-ca"

  proxy_annotation = "kubehenge.dev/proxy"
  proxy_hash       = local.proxy_enabled ? nonsensitive(sha256(jsonencode([local.cluster_api_token_secret, var.proxy]))) : ""
  proxy_pod_annotations = merge(
    local.outbound_has_ca ? { (local.trusted_ca_annotation) = sha256(local.outbound_ca) } : {},
    local.proxy_enabled ? { (local.proxy_annotation) = local.proxy_hash } : {},
  )

  # A for expression, since the keys have different types and a conditional between them and {} has no common type.
  capi_operator_proxy_values = { for k, v in {
    podAnnotations = local.proxy_pod_annotations
    env = { manager = concat(
      local.proxy_enabled ? [for name in ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"] : {
        name      = name
        valueFrom = { secretKeyRef = { name = local.proxy_secret_name, key = name } }
      }] : [],
      local.outbound_has_ca ? [{ name = "SSL_CERT_FILE", value = local.proxy_ca_path }] : [],
    ) }
    # The chart's own volume holds the webhook certificate, so it is listed again.
    volumes = concat(
      [{ name = "cert", secret = { defaultMode = 420, secretName = "capi-operator-webhook-service-cert" } }],
      local.outbound_has_ca ? [{ name = "proxy-ca", secret = { secretName = local.proxy_secret_name, items = [{ key = "ca.crt", path = "ca.crt" }] } }] : [],
    )
    volumeMounts = { manager = concat(
      [{ name = "cert", mountPath = "/tmp/k8s-webhook-server/serving-certs", readOnly = true }],
      local.outbound_has_ca ? [{ name = "proxy-ca", mountPath = "/etc/kubehenge/proxy", readOnly = true }] : [],
    ) }
  } : k => v if local.outbound_secret_on }

  proxy_talos_env = local.proxy_enabled ? {
    HTTP_PROXY  = var.proxy.url
    HTTPS_PROXY = var.proxy.url
    NO_PROXY    = var.proxy.no_proxy
  } : {}
}

resource "helm_release" "proxy_operator" {
  count = local.outbound_secret_on ? 1 : 0

  name             = "kubehenge-proxy"
  namespace        = "capi-operator-system"
  create_namespace = true
  chart            = "${path.module}/charts/proxy"
  replace          = true
  max_history      = 10
  wait             = true

  values = [yamlencode({
    chartDigest = local.chart_digests.proxy
    secret      = { name = local.proxy_secret_name }
    data        = local.proxy_secret_plain
  })]

  set_sensitive = [for k, v in local.proxy_secret_encoded : {
    name  = "encodedData.${k}"
    value = v
    type  = "string"
  }]

  depends_on = [data.talos_cluster_health.this]
}
