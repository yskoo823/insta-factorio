#!/bin/bash

docker buildx build \
  --platform linux/amd64 \
  -f assets/Dockerfile \
  -t ACCOUNT_ID.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/factorio:latest \
  --push \
  assets/