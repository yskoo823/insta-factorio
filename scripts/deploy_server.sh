#!/bin/bash

ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text --profile terraform)
aws ecr get-login-password --region us-west-2 --profile terraform \
  | docker login --username AWS --password-stdin \
    "${ACCOUNT_ID}.dkr.ecr.us-west-2.amazonaws.com" &&
aws eks update-kubeconfig --name insta-factorio --region us-west-2 --profile terraform &&
docker buildx build \
  --platform linux/amd64 \
  -f Dockerfile \
  -t "${ACCOUNT_ID}.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/server:latest" \
  --push \
  . &&
kubectl rollout restart deployment/insta-factorio -n insta-factorio
