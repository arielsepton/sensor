FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags=-s -o /box-sensor .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /box-sensor /box-sensor
ENTRYPOINT ["/box-sensor"]
