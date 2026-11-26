# Image mirror (T117, FR-054): with image_mirror on, the platform pulls both
# images through an Azure Container Registry in the adopter's subscription
# instead of from the public registry. The registry's artifact cache pulls each
# image from upstream on first use and keeps it, so a deleted or unreachable
# upstream image keeps working once cached. Nothing is pushed and no upstream
# credentials are stored: only upstreams that ACR's artifact cache can read
# anonymously are accepted (Docker Hub, for one, needs a credential set).
#
# The registry has no admin user and no anonymous pull; the API and each
# workspace identity get AcrPull (pull only) on it, exactly as with an
# image_registry the adopter brings. The two settings are alternatives: the root
# refuses both at once.
#
# Fixed cost: ACR Basic, 0.1666 USD a day (about 5.07 USD a month), with 10 GB of
# storage included (Azure retail prices, eastus, November 2026).

locals {
  # Upstream registries ACR's artifact cache reads without credentials
  # (learn.microsoft.com/azure/container-registry/artifact-cache-overview).
  mirror_upstreams = [
    "mcr.microsoft.com",
    "ghcr.io",
    "quay.io",
    "public.ecr.aws",
    "registry.k8s.io",
    "gcr.io",
    "nvcr.io",
    "registry.access.redhat.com",
  ]

  # <host>/<repository>@sha256:<digest>, split for the cache rules.
  mirror_sources = {
    for k, i in { planapi = var.planapi_image, runner = var.runner_image } : k => try(
      regex("^(?P<host>[^/]+)/(?P<repo>[a-z0-9._/-]+)@(?P<digest>sha256:[0-9a-f]{64})$", i),
      { host = "", repo = "", digest = "" },
    )
  }
}

resource "azurerm_container_registry" "mirror" {
  count = var.image_mirror ? 1 : 0
  # 5-50 letters and digits, globally unique.
  name                = "cr${local.compact}${local.suffix}"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  sku                 = "Basic"
  admin_enabled       = false
  tags                = var.tags

  lifecycle {
    precondition {
      condition     = var.image_registry == null
      error_message = "image_mirror and image_registry are alternatives: image_mirror creates a registry that caches the public images, image_registry uses one you already have and have pushed the images to. Set one of them."
    }
    precondition {
      condition     = alltrue([for k, s in local.mirror_sources : contains(local.mirror_upstreams, s.host)])
      error_message = "image_mirror: ACR's artifact cache reads only ${join(", ", local.mirror_upstreams)} without credentials, and the images come from ${join(" and ", distinct([for s in values(local.mirror_sources) : s.host]))}. Push the images to a registry of your own and set image_registry instead."
    }
  }
}

# One rule per image: <registry>/mirror/<name> caches the upstream repository.
resource "azurerm_container_registry_cache_rule" "mirror" {
  for_each              = var.image_mirror ? local.mirror_sources : {}
  name                  = "specplan-${each.key}"
  container_registry_id = azurerm_container_registry.mirror[0].id
  source_repo           = "${each.value.host}/${each.value.repo}"
  target_repo           = "mirror/${each.key}"
}

locals {
  # Known at plan time, so it can drive count.
  private_registry = var.image_mirror || var.image_registry != null

  # The registry the platform pulls from with managed identities: the mirror,
  # the adopter's own registry, or none (anonymous pulls of public images).
  registry = var.image_mirror ? {
    server = azurerm_container_registry.mirror[0].login_server
    id     = azurerm_container_registry.mirror[0].id
  } : var.image_registry

  # The same digests, through the mirror when it is on.
  images = var.image_mirror ? {
    for k, s in local.mirror_sources : k => "${azurerm_container_registry.mirror[0].login_server}/${azurerm_container_registry_cache_rule.mirror[k].target_repo}@${s.digest}"
    } : {
    planapi = var.planapi_image
    runner  = var.runner_image
  }
}
