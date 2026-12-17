FROM golang:1.27
WORKDIR /app
COPY . .
RUN go build -o pokeapp main.go
<<<<<<< HEAD
CMD ["./pokeapp"]
=======
CMD ["./pokeapp"]
>>>>>>> d1b7b85 (Nouveau contenair pour Le R)
