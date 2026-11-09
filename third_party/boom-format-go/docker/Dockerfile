ARG GO_VERSION=1.22
FROM golang:${GO_VERSION}-alpine

WORKDIR /app

# Copy Go module files
COPY go.mod go.sum* ./
RUN go mod download 2>/dev/null || true

# Copy source files
COPY . .

# Build and test
RUN go mod tidy
CMD ["go", "test", "./boom/...", "-bench=.", "-benchmem"]
