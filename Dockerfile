FROM golang:1.22 AS build
WORKDIR /app
COPY . .
RUN CGO_ENABLED=0 go build -o quelpoke .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /app/quelpoke /quelpoke
EXPOSE 8080
ENTRYPOINT ["/quelpoke"]
