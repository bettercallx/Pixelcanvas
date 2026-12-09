FROM golang:1.27-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./
RUN CGO_ENABLED=0 go build -o /pixelcanvas .

FROM alpine:3.20
COPY --from=build /pixelcanvas /pixelcanvas
COPY web /web

EXPOSE 8080
ENTRYPOINT ["/pixelcanvas"]
