# Builds the homelab command, for install.sh and `homelab self-update`. The context is what `git archive` gives of the
# commit, so nothing that was not committed gets in.
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG COMMIT
RUN test -n "$COMMIT"
RUN go build -trimpath -ldflags "-s -w -X homelab/internal/version.Commit=$COMMIT" -o /out/homelab ./cmd/homelab

FROM scratch
COPY --from=build /out/ /
