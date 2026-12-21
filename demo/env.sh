# Source this file: . demo/env.sh
# Points the AWS SDK and CLI at the local moto server, and the bot at ConfigHub
# with your current cub session.
export AWS_ENDPOINT_URL=http://127.0.0.1:4566
export AWS_REGION=us-east-1
export AWS_DEFAULT_REGION=us-east-1
export AWS_ACCESS_KEY_ID=test
export AWS_SECRET_ACCESS_KEY=test
export CONFIGHUB_URL=https://hub.confighub.com
CONFIGHUB_TOKEN=$(cub auth get-token)
export CONFIGHUB_TOKEN
CLOUDFACTS_CONFIG_FILE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/config.yaml"
export CLOUDFACTS_CONFIG_FILE


# ssmh reads and writes parameters in moto.
ssmh() { uv run -q --with boto3 "$(dirname "${BASH_SOURCE[0]}")/ssm.py" "$@"; }
