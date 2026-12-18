# ---------- 1. Compilation ----------
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
# binaire statique (pas de libc), sans infos de debug : ~6 Mo
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/pokeapp . \
 && mkdir -p /out/data

# ---------- 2. Image finale : rien d'autre que le binaire ----------
FROM scratch
COPY --from=build /out/pokeapp /pokeapp
# dossier des sauvegardes, appartenant à l'utilisateur non-root
COPY --from=build --chown=65532:65532 /out/data /data
ENV DATA_DIR=/data PORT=8080
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/pokeapp"]
