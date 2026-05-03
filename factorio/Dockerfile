FROM golang:1.25 AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o factorio-session-wrapper ./factorio/wrapper

FROM amazonlinux:2023 AS setup
RUN dnf install -y tar xz && dnf clean all
WORKDIR /opt/factorio
COPY factorio/assets/factorio-headless*.tar.xz /tmp/factorio.tar.xz
RUN tar -xJf /tmp/factorio.tar.xz --strip-components=1 -C /opt/factorio && rm /tmp/factorio.tar.xz
RUN mkdir -p /factorio/saves /factorio/config
COPY factorio/assets/server-settings.json /factorio/config/server-settings.json
COPY --from=build /app/factorio-session-wrapper /factorio-session-wrapper

FROM scratch
COPY --from=setup / /
EXPOSE 34197/udp
