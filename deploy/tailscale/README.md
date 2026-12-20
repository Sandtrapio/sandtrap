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
   tailnet) for 6443/22/10250, and the tailnet's real other tags, groups and
   named member accounts reaching gateway:8080. Do not use `autogroup:member`
   as a test `src`: the policy reference shows users and tags there, and an
   autogroup has been reported to fail validation (tailscale/tailscale#12370).
   Keep looking for autogroup rules in step 2. The patch can only use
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

# Log sender tailnet policy patch (SB-164)

`log-sender-grant.json` is a proposed PATCH in the same style as
`health-probe-grant.json`. It lets `tag:sandtrap-log-sender` reach
`tag:sandtrap-log-gateway` on `tcp:9318` and nothing else. It belongs to the log
ingest gateway of [ADR 0007](../../docs/architecture/adr/0007-central-log-store-and-apps-outside-the-cluster.md).
Rollout and rollback steps are in section 10 of the Maintainer Runbook.

Apply it with the same checks as above: read the live policy, look for wildcard
or `autogroup` rules that cover the gateway tag or port 9318, merge on a copy,
run the tests, then save. The tests include a deny for the health probe tag and
for `tag:k8s-operator`. Add deny tests for your real other tags and for named
member accounts (not `autogroup:member`, see above).

Tags:

- `tag:sandtrap-log-gateway` is owned by `tag:k8s-operator`, because the
  operator must own the tag it gives to the proxy. Tags apply only when the
  proxy is created.
- `tag:sandtrap-log-sender` is owned by `autogroup:admin`. This is an explicit
  choice, as for the probe tag.

One shared sender tag or one tag per app. This patch uses one shared tag as the
default. The gateway does not check `service.name`, so any sender with the
shared tag can claim any `service.name`, including another app's. With one tag
per app (for example `tag:sandtrap-log-sender-hydro`) the grant lists each tag,
and a leaked key exposes only one app's access. It still does not bind a tag to
a `service.name`, because the gateway does not read the tag. That would need a
gateway per app. Decide this before the second app is added.

Rollback: remove the grant, revoke the sender auth keys (they only stop new
enrollment), remove the enrolled sender devices, and confirm that a former
sender can no longer connect; then remove the added tests and both tagOwners
entries and the gateway as in the runbook (section 10.2). Revoking an auth key
alone leaves enrolled devices authorized.
