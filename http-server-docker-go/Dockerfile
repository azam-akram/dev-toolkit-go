FROM golang:1.27.1-alpine AS builder

WORKDIR /app

COPY . .

RUN go build -o http-server-go ./cmd

# Start a fresh runtime stage
FROM alpine:latest

# Set the current working directory inside the container
WORKDIR /app

# Copy the built executable from the builder stage
COPY --from=builder /app/http-server-go .

# Expose the port on which the application will listen
EXPOSE 8080

# Command to run the Go application
CMD ["./http-server-go"]

##
#In simple words, think of the **builder** stage as your heavy workshop with all the tools, and the **alpine:latest** stage as the clean, empty delivery box you send out to the customer.

#Here is the difference between the two lines:

### 1. `FROM golang:1.27.1-alpine AS builder` (The Workshop)

#* **What it is:** This is a heavy, fully-equipped development environment. It includes the Go compiler, source code, standard libraries, and all the tools needed to translate your human-readable Go code into a raw computer program (binary).
#* **Why we use it:** You need this environment to *build* the application, but it is very large (hundreds of megabytes).

### 2. `FROM alpine:latest` (The Delivery Box)

#* **What it is:** This is a brand-new, ultra-lightweight, bare-bones Linux operating system image (Alpine Linux is only about 5 MB). It does **not** have the Go compiler, your source code, or any build tools.
#* **Why we use it:** Once your Go program is built into a single compiled file (`http-server-go`), **you don't need Go anymore** to run it! You just need a tiny operating system environment to execute that file.

#---

### Why do it this way? (Multi-Stage Build)

#By using both, you get two massive benefits:

#1. **Tiny Final Image Size:** Your final container only contains the tiny Alpine OS and your compiled app, saving gigabytes of storage and making downloads/deployments lightning fast.
#2. **Better Security:** Because the final container doesn't have the Go compiler or source code, hackers have fewer tools available if the container is ever compromised.