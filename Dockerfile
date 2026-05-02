FROM golang:1.25 AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o server .

FROM amazonlinux:2023
COPY --from=build /app/server /server
ENTRYPOINT ["/server"]
