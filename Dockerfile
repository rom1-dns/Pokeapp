FROM golang:1.27
COPY . .
CMD ["go", "run", "main.go"]