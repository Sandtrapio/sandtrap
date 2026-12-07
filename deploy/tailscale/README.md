# Health probe tailnet policy patch (SB-145)

`health-probe-grant.json` is a proposed PATCH, not a full policy. Merge its
`tagOwners` entries, the single `grants` entry and the `tests` entries into the
live tailnet policy file. Plain JSON here; the live file may be HuJSON.

## Before applying

1. Read the live policy (needs authenticated tailnet policy read access, which
   the implementing session did NOT have; this is a recorded dependency for the
   delegated validator).
2. Check for overlapping allows: wildcard `*` src/dst grants or ACLs,
   `autogroup:member`, any rule covering `tag:sandtrap-health-gateway` or port
   8080, subnet routers and exit nodes that could give the probe another path.
3. Tag owners: `tag:sandtrap-health-gateway` is owned by `tag:k8s-operator`
   (the operator tag must own the tag it assigns to proxies). The probe tag
   owner is an explicit choice; the patch uses `autogroup:admin`.
   Verified (reviewer): the operator's tag must own the proxy tags, and tags
   apply only at proxy creation, so changing them means recreating the Service:
   https://tailscale.com/docs/kubernetes-operator/reference/tags
4. Add extra deny tests: the K3s node's own tailnet identity (if on the
   tailnet) for 6443/22/10250, and the tailnet's real other tags, users and
   `autogroup:member` reaching gateway:8080. The patch can only use
   `tag:k8s-operator` as a representative ungranted source.

## Validate without applying

Use the admin console policy editor preview (tests run on save and a failing
test rejects the update), or the policy validate API
`POST /api/v2/tailnet/{tailnet}/acl/validate`. The endpoint was only confirmed
from a third-party mirror, not first-party docs, and it validates a FULL
policy, not a patch. The validator must merge this patch into a copy of the
live policy and validate that copy. Do not commit credentials.

## Rollback

Remove the grant, the added tests and both tagOwners entries; revoke the probe
node and its auth key; delete the gateway Service (`kubectl delete -k
deploy/health-gateway`) so the operator removes its proxy node.
