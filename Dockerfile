FROM golang:1.27
WORKDIR /app
COPY . .
RUN go build -o pokeapp main.go
CMD ["./pokeapp"]
