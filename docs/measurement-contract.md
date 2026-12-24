# Measurement contract

- Elapsed time starts immediately before constructing the request.
- Elapsed time ends after the bounded response read or an error.
- Elapsed time includes connection setup and response handling.
- The request deadline also applies while reading the body.
- HTTP error statuses are recorded separately from transport errors.
- Response reads are limited to 64 KiB.
- Redirects are reported without being followed.
- DNS, TCP, and TLS timings are not measured separately yet.