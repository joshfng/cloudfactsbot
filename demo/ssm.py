"""Tiny SSM helper for the demo (the AWS CLI v1 fetches URL-shaped values).

Run with: uv run --with boto3 demo/ssm.py <command> ...
  put <name> <value> [--secure]
  delete <name>
  list <path>
"""

import sys

import boto3

ssm = boto3.client("ssm")


def main(argv: list[str]) -> None:
    cmd, *args = argv
    if cmd == "put":
        secure = "--secure" in args
        name, value = [a for a in args if a != "--secure"]
        ssm.put_parameter(
            Name=name,
            Value=value,
            Type="SecureString" if secure else "String",
            Overwrite=True,
        )
    elif cmd == "delete":
        ssm.delete_parameter(Name=args[0])
    elif cmd == "list":
        pages = ssm.get_paginator("get_parameters_by_path").paginate(
            Path=args[0], Recursive=True
        )
        for page in pages:
            for p in page["Parameters"]:
                print(p["Name"], p["Type"])
    else:
        sys.exit(f"unknown command {cmd}")


if __name__ == "__main__":
    main(sys.argv[1:])
