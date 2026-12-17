(
echo FROM golang:1.27
echo WORKDIR /app
echo COPY . .
echo RUN go build -o pokeapp main.go
echo CMD ["./pokeapp"]
) > Dockerfile
type Dockerfile