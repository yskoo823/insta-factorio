#!/bin/bash

ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text --profile terraform)
aws ecr get-login-password --region us-west-2 --profile terraform \
  | docker login --username AWS --password-stdin \
    "${ACCOUNT_ID}.dkr.ecr.us-west-2.amazonaws.com" &&
aws eks update-kubeconfig --name insta-factorio --region us-west-2 --profile terraform &&
docker buildx build \
  --platform linux/amd64 \
  -f services/gateway/Dockerfile \
  -t "${ACCOUNT_ID}.dkr.ecr.us-west-2.amazonaws.com/insta-factorio/gateway:latest" \
  --push \
  . &&
kubectl rollout restart deployment/gateway -n insta-factorio-gateway
