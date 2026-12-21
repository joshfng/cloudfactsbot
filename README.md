# cloudfactsbot

cloudfactsbot copies infrastructure outputs from AWS into
[ConfigHub](https://confighub.com): IAM role ARNs, database endpoints, queue
URLs. Your Kubernetes config links to those values instead of carrying
hand-copied ones. When an output changes, every config that uses it gets a
reviewable diff, and the change ships through ConfigHub's normal release
process.

Status: working MVP. One source (SSM Parameter Store), polling only, run
locally. The design, the open questions and the test results are in
[SPEC.md](SPEC.md).

## The problem

Terraform creates the AWS resources and Kubernetes runs the apps that use them.
The apps need values Terraform produced. The common example is an IAM role ARN
on a ServiceAccount annotation, so pods can assume that role.

Those values usually move between the two by hand:

| Approach                                                                             | What goes wrong                                                          |
| ------------------------------------------------------------------------------------ | ------------------------------------------------------------------------ |
| Copy and paste into YAML                                                             | Goes stale silently; nobody knows which manifests hold which value       |
| Terraform writes Kubernetes objects directly                                         | Skips review; no history in the config system                            |
| Look the value up when the app starts (External Secrets Operator, Flux substitution) | Nothing is checked before deploy; no diff; no list of who uses the value |

None of these can tell you, before the change ships, what's affected if an
output changes.

## How it works

```text
Terraform ──writes──> SSM Parameter Store  (/confighub/dev/app/...)
                              │
                              │  cloudfactsbot polls
                              ▼
             ConfigHub fact unit  infra-facts-dev/app
               outputs:
                 app_role_arn: arn:aws:iam::111111111111:role/app
                 orders_queue_url: https://sqs.../orders
                              │
                              │  ConfigHub Link
                              ▼
             ServiceAccount unit  cloudfacts-demo/app-sa
               eks.amazonaws.com/role-arn: <filled in from the fact unit>
                              │
                              │  cub release publish
                              ▼
                    Argo CD ──> cluster
```

1. **Terraform publishes the outputs** you want to share as SSM parameters under
   an agreed prefix, using `aws_ssm_parameter`. Publishing is a deliberate
   choice per value.
2. **The bot reads the prefix** and writes the values into one ConfigHub Unit,
   a _fact unit_. A fact unit records what exists in AWS. The bot is its only
   author.
3. **A ConfigHub Link** copies one value from the fact unit into a specific
   place in your config, such as the ServiceAccount's role annotation.
4. **When an output changes**, the bot writes a new fact-unit revision, and the
   Link produces a new revision of every config that uses the value. Those
   revisions go through the same validation, approval and release steps as any
   other change.

The bot never edits your app config. Moving values into it is the Link's job.

The fact unit the bot writes looks like this:

```yaml
# Observed by cloudfactsbot from source dev-app.
# Do not edit: the next observation overwrites this unit. Link to it instead.
configHub:
  configSchema: cloudfactsbot.example/v1alpha1
  configName: dev-app
outputs:
  app_role_arn: arn:aws:iam::111111111111:role/app
  orders_queue_url: https://sqs.us-east-1.amazonaws.com/111111111111/orders
```

## What you get over a runtime lookup

- **Review before deploy.** A changed ARN shows up as a diff on each config
  that uses it, and nothing reaches the cluster until it's released.
- **History.** The fact unit's revisions record what each output was, and when
  it changed.
- **A consumer list.** Links answer "who uses this ARN?"
- **A gate on missing values.** A config whose value doesn't exist yet can't be
  released.

## Safety rules

- **Secrets never reach ConfigHub.** `SecureString` parameters are never
  decrypted and are skipped by name.
- **A credential-shaped value stops the write.** If a plain parameter looks like
  a credential (a PEM block, an AWS access key ID, a URL with a password, a
  long high-entropy token), the bot writes nothing for that source.
- **Logs and revision descriptions name keys, never values.** For example:
  `cloudfactsbot observed dev-app: app_role_arn changed`.
- **It never empties a unit by accident.** If AWS is unreachable, or returns
  nothing for a unit that holds values, the bot leaves the unit as it is.
- **It writes only units it owns.** It refuses to write a unit labeled for a
  different source.
- **No change, no revision.** Output is deterministic, so an idle source writes
  nothing.

## When an output is deleted

When a parameter disappears from SSM, the bot keeps the key and sets its value
to `confighubplaceholder`, ConfigHub's marker for a missing value. The Link
carries the placeholder into every config that uses the value.

ConfigHub's `vet-placeholders` check then blocks those configs from being
released, while the cluster keeps running the last released value. Putting the
parameter back clears the block.

The bot does this because ConfigHub doesn't handle the deletion on its own:

- **Link updates automatically:** the Link passes over the missing value without
  an error, and the config keeps the old value and can still be released.
- **Link updated by hand:** the resolve fails with `ProvidedNotFound`.

[SPEC.md](SPEC.md) has the details.

## Quick start

The full walkthrough, which creates a fake ARN in a local AWS stand-in and ends
with a ServiceAccount in the kind cluster, is in
[demo/README.md](demo/README.md). In short:

```console
uvx --from 'moto[server]' moto_server -H 127.0.0.1 -p 4566   # separate terminal
go build -o cloudfactsbot .
. demo/env.sh
ssmh put /confighub/dev/app/app_role_arn arn:aws:iam::111111111111:role/app-v1
cub space create infra-facts-dev
./cloudfactsbot -once
cub unit data --space infra-facts-dev app
```

## Running it

| Variable                     | Purpose                                                                                      |
| ---------------------------- | -------------------------------------------------------------------------------------------- |
| `CONFIGHUB_URL`              | ConfigHub server, such as `https://hub.confighub.com`                                        |
| `CONFIGHUB_TOKEN`            | Session token for local use (`cub auth get-token`)                                           |
| `CONFIGHUB_AUTH_PRIVATE_KEY` | For a ConfigHub ServiceAccount: a JWK, or a path to one. Use it instead of `CONFIGHUB_TOKEN` |
| `CLOUDFACTS_CONFIG_FILE`     | Path to the configuration document                                                           |
| `AWS_*`                      | Standard AWS SDK settings. `AWS_ENDPOINT_URL` points the bot at a local emulator             |

`-once` runs a single cycle and exits. Without it, the bot polls every
`defaults.pollInterval`.

With a ServiceAccount, the bot needs `View`, `ViewChildren`, `CreateChildren`
and `EditChildren` on the fact Spaces only. On the AWS side it needs
`ssm:GetParametersByPath` on its prefixes.

## Configuration

```yaml
defaults:
  space: infra-facts-dev # Space the fact units live in
  pollInterval: 5m
sources:
  - id: dev-app # source label on the unit, and its configName
    unit: app # unit slug; defaults to id
    include: [app_role_arn] # optional allowlist; other keys are dropped
    ssm:
      region: us-east-1
      path: /confighub/dev/app/ # must start and end with /
```

Parameter names under the prefix become keys: lowercased, with anything outside
`[a-z0-9_]` replaced by `_`. For example, `/confighub/dev/app/db/host` becomes
`db_host`.

## Linking your config to a fact

```console
cub link create --space <consumer-space> app-role-arn <consumer-unit> infra-facts-dev/app \
  --update-type TransformPaths --auto-update \
  --upstream-path 'arn=cloudfactsbot.example/v1alpha1:dev-app:outputs.app_role_arn' \
  --downstream-path 'v1/ServiceAccount:<namespace>/<name>:metadata.annotations.eks~1amazonaws~1com/role-arn={{.Params.arn}}'
```

- **`--upstream-path`** names the value in the fact unit, as
  `<schema>:<configName>:<path>`.
- **`--downstream-path`** names where the value goes, as
  `<apiVersion/Kind>:<namespace>/<name>:<path>`. In the path, `~1` stands for
  `.` inside a key.
- **Before the link exists**, put `confighubplaceholder` at the target path, so
  the config can't be released until it's linked.

Use automatic updates where facts should flow straight through, such as dev.
Use `--no-auto-update` where a change should wait for review: the link is then
marked stale until someone runs `cub unit resolve`. Use this for prod.

## Limitations

- **One source type.** Only SSM Parameter Store. Terraform Cloud outputs and
  CloudFormation exports are planned. Reading raw Terraform state is
  deliberately left out, because state files hold secrets.
- **Polling only.** No EventBridge or webhook triggers yet.
- **Runs locally.** No container image or installer package yet.
- **Tombstones are never pruned.** A deleted output stays in the fact unit as a
  placeholder.
- **One environment.** The MVP doesn't yet show how a base, dev and prod set of
  variants should each link to their own environment's fact unit. That's
  ConfigHub's open question #5313, and the next thing to prototype.
- **Unstable schema.** `cloudfactsbot.example/v1alpha1` may change.

## Files

| Path            | Purpose                                                           |
| --------------- | ----------------------------------------------------------------- |
| `main.go`       | Flags, startup, poll loop                                         |
| `config.go`     | Environment and configuration document                            |
| `ssm.go`        | SSM Parameter Store source                                        |
| `facts.go`      | Key selection, rendering, diff wording, secret checks, tombstones |
| `reconcile.go`  | Turns one source into one fact unit                               |
| `confighub.go`  | ConfigHub API client, adapted from registrybot (MIT)              |
| `facts_test.go` | Unit tests                                                        |
| `demo/`         | End-to-end walkthrough on the kind cluster, plus teardown         |
| `SPEC.md`       | Design, open questions, MVP results                               |

## Tests

```console
go test ./...
```

The unit tests cover:

- Dropping sensitive values and applying the allowlist.
- Key collisions after normalization.
- Deterministic rendering.
- Revision descriptions that never contain values.
- The credential-shape checks.
- Tombstones.

The ConfigHub and cluster behavior was tested live, as recorded in
[SPEC.md](SPEC.md#mvp-results).
