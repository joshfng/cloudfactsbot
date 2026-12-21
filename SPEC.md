# cloudfactsbot: spec

Status: draft, for discussion. An SSM-only MVP is built and was run against
the local kind cluster; see [MVP results](#mvp-results).

## Summary

cloudfactsbot reads infrastructure outputs that Terraform or AWS already
publish (IAM role ARNs, RDS endpoints, SQS queue URLs, ACM certificate ARNs,
subnet and security group IDs) and keeps them in ConfigHub as **fact units**.
Kubernetes config links to those fact units instead of carrying hand-copied
values. When an output changes, every Unit that uses it gets a new revision with
a reviewable diff. That revision then goes through the same Triggers, approvals
and promotion as any other change.

It follows the pattern registrybot set: a plain ConfigHub client, the only
author of its fact units, and blind to who consumes them. registrybot's design
doc calls itself a prototype meant to inform open product questions about fact
units (confighub#5062, #5313). This is a second fact source with harder
properties: per-environment values, rare but high-impact changes, and a real
risk of leaking secrets. Its main value to ConfigHub is the cases it forces
those questions to answer.

## Problem

Teams that run Terraform alongside Kubernetes move outputs into manifests in one
of three ways:

| Approach                            | Example                                                             | What goes wrong                                                    |
| ----------------------------------- | ------------------------------------------------------------------- | ------------------------------------------------------------------ |
| Copy and paste                      | ARN pasted into a ServiceAccount annotation                         | Goes stale silently; nobody knows which manifests hold which value |
| Terraform writes Kubernetes objects | `kubernetes_config_map`, Argo CD cluster-secret annotations         | Bypasses review; no history in the config system                   |
| Runtime lookup                      | External Secrets Operator over SSM, Flux `postBuild.substituteFrom` | Nothing is checked before deploy; no diff; no consumer list        |

None of them can answer "what changes if this output changes?" before it
happens.

## Goals

1. Represent selected infrastructure outputs as ConfigHub Units that consumers
   can link to by path.
2. A changed output becomes a new fact-unit revision. Links carry the change
   into consuming Units, and ConfigHub's existing gates decide when it ships.
3. A Unit whose required infrastructure value doesn't exist yet can't be
   released.
4. "Which Units use this output?" can be answered from Links.
5. No secret value ever reaches ConfigHub.

## Non-goals

- Provisioning infrastructure. Terraform, Crossplane (cub-eks-cp) and others
  already do that.
- Editing consuming Units. Links and promotion are ConfigHub's job; the bot
  writes only its own fact units.
- Secret delivery. Secrets stay in External Secrets Operator, cub-secret or
  similar. This bot carries identifiers, not credentials.
- Replacing runtime lookup for values that really must stay dynamic.

## Users and examples

Each row is an output, where it lands in Kubernetes config, and who owns it.

| Output                                                   | Consumer path                                                       | Typical owner |
| -------------------------------------------------------- | ------------------------------------------------------------------- | ------------- |
| IAM role ARN (IRSA)                                      | ServiceAccount `metadata.annotations["eks.amazonaws.com/role-arn"]` | Platform      |
| RDS endpoint                                             | Deployment env `DB_HOSTNAME`                                        | App team      |
| SQS queue URL                                            | Deployment env or ConfigMap key                                     | App team      |
| ACM certificate ARN                                      | Ingress `alb.ingress.kubernetes.io/certificate-arn`                 | Platform      |
| Karpenter node role, subnet and security group selectors | `EC2NodeClass` spec                                                 | Platform      |
| Route 53 hosted zone ID                                  | external-dns args                                                   | Platform      |

## Design

### Fact unit

- One fact unit per source per environment, for example `infra-facts-prod/data`
  for the Terraform workspace `prod-data`.
- Toolchain `AppConfig/YAML`, using the `configHub.configSchema` and
  `configHub.configName` metadata registrybot uses.
- The bot is the only author. A header comment says so.
- Label: `cloudfactsbot.example/source=<source-id>`.

```yaml
# Observed by cloudfactsbot from ssm:/confighub/prod/data/.
# Do not edit: the next observation overwrites this unit. Link to it instead.
configHub:
  configSchema: cloudfactsbot.example/v1alpha1
  configName: prod-data
outputs:
  rds_endpoint: prod.abc123.us-east-1.rds.amazonaws.com
  app_role_arn: arn:aws:iam::111111111111:role/app
  orders_queue_url: https://sqs.us-east-1.amazonaws.com/111111111111/orders
```

Rules inherited from registrybot's schema history (its `docs/design.md`):

- **No lists.** Links are path-based, and a list entry only has a positional
  path. Every output is a map key. A subnet list becomes a single string, or
  one key per subnet.
- **No timestamps or observation metadata.** The revision records when facts
  changed. Extra fields make diff noise and force the bot to strip them before
  comparing.
- **No write without a change.** The bot compares the computed document with the
  stored one and writes only when they differ. An idle source produces no
  revisions.
- **Revision description names what moved,** for example
  `cloudfactsbot observed prod-data: rds_endpoint changed`. The description never
  carries the value, in case a secret is misclassified.

### Sources

Each source is a plugin that returns `map[string]string` plus a sensitivity flag
for each key. Build them in this order:

1. **SSM Parameter Store under a prefix** (`/confighub/<env>/<group>/<key>`).
   - Terraform publishes deliberately with `aws_ssm_parameter`, so the opt-in is
     explicit.
   - The IAM policy is `ssm:GetParametersByPath` on one prefix.
   - `SecureString` parameters are treated as sensitive and skipped.
   - Change detection: EventBridge "Parameter Store Change" events on the
     prefix, with polling as the backstop.
2. **HCP Terraform / Terraform Cloud workspace outputs.**
   - The state-version outputs API returns outputs only. Outputs marked
     sensitive come back redacted and are skipped.
   - Change detection: run-completed notifications, with polling as the
     backstop.
3. **CloudFormation stack exports** (`ListExports`). Low effort, and a subset of
   shops need it.
4. **Raw Terraform state in S3: not built unless asked for.** State holds every
   secret Terraform touched, so read access is close to admin access. If it's
   ever added, it should parse `outputs` only, honor `sensitive`, and require an
   explicit acknowledgement flag.

Out of scope for v1: discovering resources by tag and calling describe APIs.
That grows the IAM surface and turns the bot into an inventory tool.

### Configuration

Same pattern as registrybot: a document read from a file (a mounted ConfigMap)
or from an `AppConfig/YAML` Unit.

```yaml
defaults:
  space: infra-facts-prod
  pollInterval: 5m
sources:
  - id: prod-data
    unit: data
    ssm:
      region: us-east-1
      path: /confighub/prod/data/
  - id: prod-network
    unit: network
    tfc:
      organization: acme
      workspace: prod-network
    include: [vpc_id, private_subnet_ids_csv, cluster_sg_id]
```

`include` is an allowlist. If it's set, unlisted outputs are dropped. That's a
second guard on top of sensitivity.

### Linking consumers

The bot doesn't create Links. Consumers wire them up in one of two ways:

- **TransformPaths Link or ManualBindings:** an explicit path from
  `outputs.app_role_arn` to the consumer's path. Most predictable, and the
  documented default.
- **NeedsProvides with a custom Attribute:** register an Attribute with
  `IsNeeded` for paths such as the IRSA annotation, so ConfigHub's automatic
  matching wires it. Less typing, but it needs a convention for how a fact key
  matches a needed path. Treat it as an experiment.

A consumer that isn't wired yet holds `confighubplaceholder` at the target path.
A Trigger running `vet-placeholders` blocks the release, which delivers goal 3
with no new code. `cub cluster up` already creates one (`no-placeholders`) on
the cluster's Target.

When an output disappears upstream, the bot drops the key. An automatic resolve
of a Link that reads it leaves the consumer's old value in place and records a
`ProvidedNotFound` [link finding](https://docs.confighub.com/guide/dependencies/#link-findings-what-a-resolve-could-not-do)
on the consumer. A Trigger running `vet-no-link-findings` in the consumer's Space
turns that into a validation error, which blocks the release.

AutoUpdate policy, as a recommended convention rather than enforced: on
everywhere, including prod. It only writes a revision, and publishing the release
is the review point for high-impact changes such as an RDS endpoint moving. With
AutoUpdate off, a deletion only marks the Link `Stale`. No finding is recorded,
so `vet-no-link-findings` has nothing to block on, and ConfigHub has no built-in
function that fails on a stale Link.

### Runtime and auth

- Runs in the customer's account or cluster and only makes outbound calls,
  matching k8sbot and registrybot.
- ConfigHub auth uses a ServiceAccount with a JWK. It needs `View`,
  `ViewChildren`, `CreateChildren` and `EditChildren` on the fact Spaces only,
  and no organization role.
- AWS auth uses the pod identity of the bot's own ServiceAccount. AWS
  credentials never leave the bot.
- Shipped as an installer package and as a plain manifest, same as registrybot.

## Security requirements

These are release blockers, not nice-to-haves.

1. Sensitive values are skipped at the source plugin, before they reach the
   document builder.
2. If sensitivity can't be determined, skip the value. The source fails closed.
3. Neither logs nor revision descriptions include values.
4. A value-shape denylist runs as a backstop before every write. It rejects
   PEM blocks, `AKIA`-prefixed keys, high-entropy strings above a length
   threshold, and connection strings with embedded credentials. A hit aborts
   the write for that source and raises an alert.
5. The AWS IAM policy is scoped to one SSM prefix, or to read-only outputs on
   the named workspaces.

## Failure modes

| Failure                 | Behavior                                                                                                                                                                                                       |
| ----------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Source unreachable      | Keep the last good revision, report the source unhealthy (metric and log), and don't empty the unit                                                                                                            |
| Output removed upstream | Key removed from the fact unit. The Link records a `ProvidedNotFound` finding and `vet-no-link-findings` blocks the consumer's release; the cluster keeps running the last released value. Needs AutoUpdate on |
| Last output removed     | Treated as a bad read: error logged, unit left as is, so consumers aren't blocked                                                                                                                              |
| Event missed            | Polling catches it within `pollInterval`                                                                                                                                                                       |
| Bot writes a bad value  | Same as any bad config: it waits in an unreleased revision for review, and the Unit's revision history gives the revert                                                                                        |
| Two bots claim one unit | Refuse to write to a unit whose source label doesn't match the bot's configured source                                                                                                                         |

## Open product questions for ConfigHub

1. **Environments and promotion (#5313).** Each environment has its own fact
   unit, but variants are cloned from a base. How should the base's Link (to
   nothing, or to a dev fact unit) become the prod variant's Link to the prod
   fact unit? What should promoting a change from dev to prod do with that
   Link? The MVP should produce at least two concrete cases for this.
2. **Marking fact units.** A label convention, a toolchain, or a unit kind?
   Should "bot is the only author" be enforced with permissions or a Guard?
3. **Target facts as an alternative sink.** `cub k8s collect` already writes
   `Cluster.*` facts to Targets, and functions read them. Should outside
   writers add namespaced facts there (for example `AWS.*`)? That suits
   cluster-scoped facts like the VPC ID, but not app-scoped ones.
4. **Events.** Channels deliver only `release.published` and
   `changeorder.promoted`, on a best-effort basis. A `unit.revised` event would
   let downstream tooling react to fact changes without polling.
5. **Deletions behind a manual Link.** With AutoUpdate off, a removed upstream
   value leaves the Link `Stale` and records no finding, so nothing blocks the
   release. Should a validating function be able to fail on a stale Link?
6. **Blast radius query.** Is there an API path from a fact unit to its
   downstream Links, all the way through to the consuming Units and their
   Targets? That's the "who uses this ARN" report.

## MVP

Scope: SSM source only, one fact unit, and one consumer, on the local kind
cluster (`dev/target`). A local moto server stands in for SSM.

Estimate: about 2 days.

Steps:

1. Write SSM parameter `/confighub/dev/app/app_role_arn`.
2. The bot creates `infra-facts-dev/app` with `outputs.app_role_arn`.
3. Create a ServiceAccount Unit with `confighubplaceholder` in the IRSA
   annotation, plus a `vet-placeholders` Trigger. Its release is blocked.
4. Add a TransformPaths Link from the fact unit to the ServiceAccount. The
   annotation fills in, and the release passes.
5. Change the parameter. Within one poll, the fact unit gets a new revision,
   and the ServiceAccount Unit shows a pending diff.
6. Delete the parameter. Observe and record what the Link and consumer do.
7. Put a `SecureString` parameter under the prefix. It never appears in the
   unit, the revision description or the logs.

Acceptance:

- [x] Steps 1–5 and 7 behave as described.
- [x] Step 6's behavior is recorded: a link finding, which a Trigger can block
      on.
- [x] Idle polling produces zero revisions. Checked over 5 cycles at a 15 second
      interval, not an hour; rendering is deterministic and unit-tested.
- [x] A Link from an `AppConfig/YAML` unit into a `Kubernetes/YAML` Unit at a
      single annotation works.

## MVP results

Run on 2026-12-21 against hub.confighub.com and the kind cluster `dev`, with
the code in this directory and the walkthrough in
[demo/README.md](demo/README.md).

| Step                           | Result                                                                                                                                                                    |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1–2                            | Fact unit `infra-facts-dev/app` created with both String parameters. The SecureString was skipped by name                                                                 |
| 3                              | `app-sa` failed `dev/no-placeholders/vet-placeholders`; `cub release publish` returned HTTP 422                                                                           |
| 4                              | TransformPaths link `app-role-arn` filled the annotation; release published; Argo synced the ServiceAccount into the cluster with the ARN                                 |
| 5, AutoUpdate on               | New fact revision, then a new `app-sa` revision with a one-line diff, waiting for release                                                                                 |
| 5, AutoUpdate off              | Link went `Stale: true`; `cub unit resolve --dry-run` showed the pending change; resolve applied it                                                                       |
| 6, no findings Trigger         | Consumer kept the old ARN and got a `ProvidedNotFound` link finding. No validation error, so it could still be released                                                   |
| 6, with `vet-no-link-findings` | `cub release publish` returned HTTP 422 and the cluster kept the last released ARN. Restoring the parameter cleared the finding, and the next release reached the cluster |
| 6, AutoUpdate off              | Link went `Stale: true` with no finding, and the consumer could still be released with the Trigger in place. Manual resolve failed with `ProvidedNotFound`                |
| 7                              | No revision (9 checked) and no revision description contains the SecureString's name or value                                                                             |
| Backstop                       | A String parameter holding an AWS access key ID was refused; no revision written                                                                                          |
| Source unreachable             | Error logged, no revision written                                                                                                                                         |
| Empty observation              | Refused to empty a populated unit                                                                                                                                         |

An earlier version of the bot kept deleted keys with `confighubplaceholder` as
their value, because the link finding had been missed. ConfigHub covers this
case, so that was removed.

Not covered: environments and promotion (open question 1). The MVP has one
environment, so it produced no cases for #5313; that needs a base/dev/prod
variant tree with a fact unit per environment.

## Risks

- **Small surface.** As a tool this is a week of work. It's worth doing as an
  input to ConfigHub's fact-unit design and as a demo customers recognize, not
  as a product on its own.
- **Adoption.** Teams happy with External Secrets Operator for runtime values
  won't switch for config-time visibility alone. The pitch is the release gate
  and the consumer list.
- **Secret leakage.** One leak ends the idea. That's why the security section
  has several independent layers.
- **Product drift.** If ConfigHub settles #5313 differently, the fact-unit shape
  and linking conventions here change. Keep the schema at `v1alpha1`, and don't
  promise stability.
