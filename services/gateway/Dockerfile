FROM golang:1.22 AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o gateway ./services/gateway

FROM amazonlinux:2023
COPY --from=build /app/gateway /gateway
ENTRYPOINT ["/gateway"]
