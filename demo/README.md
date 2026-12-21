# Demo: SSM to a ServiceAccount on kind

Takes an IAM role ARN from SSM Parameter Store to a ServiceAccount annotation in
the kind cluster, through a fact unit, a link, the placeholder gate and a
release. A local [moto](https://github.com/getmoto/moto) server stands in for
AWS, so nothing touches a real account.

What it creates:

- **In ConfigHub:** Spaces `infra-facts-dev` and `cloudfacts-demo`, and a
  `cloudfacts-demo` Application unit in `dev-argo-apps`.
- **In the cluster:** the `cloudfacts-demo` Namespace and Argo CD Application.

`teardown.sh` removes all of it.

## Prerequisites

- The kind cluster from `cub cluster up`, with Argo CD pulling `dev-argo-apps`.
- A valid `cub` session (`cub auth status`).
- `go` and `uv` on the PATH.

Run every command from `cloudfactsbot/`.

## 1. Start the SSM stand-in and seed it

In its own terminal:

```console
uvx --from 'moto[server]' moto_server -H 127.0.0.1 -p 4566
```

Then:

```console
go build -o cloudfactsbot .
. demo/env.sh
ssmh put /confighub/dev/app/app_role_arn arn:aws:iam::111111111111:role/app-v1
ssmh put /confighub/dev/app/orders_queue_url https://sqs.us-east-1.amazonaws.com/111111111111/orders
ssmh put /confighub/dev/app/db_password correct-horse-battery-staple --secure
```

`env.sh` points the AWS SDK at moto and the bot at ConfigHub with your session
token. moto keeps state in memory, so restarting it means seeding again.

## 2. Create the fact unit

```console
cub space create infra-facts-dev
./cloudfactsbot -once
cub unit data --space infra-facts-dev app
```

The unit holds `app_role_arn` and `orders_queue_url`. The log says
`db_password` was skipped as sensitive. Running the bot again prints
`no change` and writes no revision.

## 3. A consumer that can't ship yet

```console
cub space create cloudfacts-demo
cub space update cloudfacts-demo --release-target dev/target
cub unit create --space cloudfacts-demo namespace demo/manifests/namespace.yaml
cub unit create --space cloudfacts-demo app-sa demo/manifests/serviceaccount.yaml
cub release publish cloudfacts-demo --dry-run
```

The ServiceAccount's annotation is `confighubplaceholder`, so the Target's
`no-placeholders` Trigger fails it and the publish returns HTTP 422.

## 4. Link it and deploy

```console
cub link create --space cloudfacts-demo app-role-arn app-sa infra-facts-dev/app \
  --update-type TransformPaths --auto-update \
  --upstream-path 'arn=cloudfactsbot.example/v1alpha1:dev-app:outputs.app_role_arn' \
  --downstream-path 'v1/ServiceAccount:cloudfacts-demo/app:metadata.annotations.eks~1amazonaws~1com/role-arn={{.Params.arn}}'
cub release publish cloudfacts-demo
cub unit create --space dev-argo-apps cloudfacts-demo demo/manifests/application.yaml
cub release publish dev-argo-apps
kubectl get sa -n cloudfacts-demo app -o yaml
```

The annotation fills in, validation passes, and Argo CD syncs the ServiceAccount
into the cluster.

## 5. Change the output

```console
ssmh put /confighub/dev/app/app_role_arn arn:aws:iam::111111111111:role/app-v2
./cloudfactsbot -once
cub unit diff --space cloudfacts-demo app-sa
```

The fact unit gets a revision named `app_role_arn changed`, and the link writes
a new `app-sa` revision with a one-line diff. Nothing reaches the cluster until
`cub release publish cloudfacts-demo`.

## 6. Remove the output

First add a Trigger that blocks a release when a link has lost its value. It's
in the demo Space, so it doesn't affect anything else on the cluster:

```console
cub trigger create --space cloudfacts-demo no-link-findings \
  Mutation Kubernetes/YAML vet-no-link-findings
```

Then delete the parameter:

```console
ssmh delete /confighub/dev/app/app_role_arn
./cloudfactsbot -once
cub unit get --space cloudfacts-demo app-sa -o jq='.Unit.LinkFindings'
cub release publish cloudfacts-demo
```

The fact unit no longer has `app_role_arn`. `app-sa` keeps the old ARN and gets
a `ProvidedNotFound` link finding, so the publish returns HTTP 422. The cluster
keeps the last released ARN.

Put it back and release:

```console
ssmh put /confighub/dev/app/app_role_arn arn:aws:iam::111111111111:role/app-v3
./cloudfactsbot -once
cub release publish cloudfacts-demo
```

## 7. Secrets stay out

- `db_password` is a SecureString. It never appears in any revision or log.
- A plain String parameter that looks like a credential is refused, and the bot
  writes nothing for that source:

  ```console
  ssmh put /confighub/dev/app/leaked_key AKIAIOSFODNN7EXAMPLE
  ./cloudfactsbot -once
  ssmh delete /confighub/dev/app/leaked_key
  ```

## Teardown

```console
bash demo/teardown.sh
```

Then stop moto with Ctrl-C.
