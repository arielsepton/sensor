"""HTTPS server whose log is the ground truth: each TCP connection, its bytes and its requests."""

import json
import socket
import socketserver
import ssl
import sys
import time

context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/certs/server.pem", "/certs/server.key")


def log(event, **fields):
    print(json.dumps({"at": time.time_ns(), "event": event, **fields}), flush=True)


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        client = "%s:%d" % self.client_address
        log("accepted", client=client)
        if not self.request.recv(1, socket.MSG_PEEK):
            log("closed_without_data", client=client)
            return
        log("received_data", client=client)
        with context.wrap_socket(self.request, server_side=True) as tls:
            stream = tls.makefile("rb")
            while line := stream.readline().decode().strip():
                method, path, _ = line.split(" ", 2)
                length = 0
                while header := stream.readline().decode().strip():
                    name, _, value = header.partition(":")
                    if name.lower() == "content-length":
                        length = int(value)
                stream.read(length)
                log("request", client=client, method=method, path=path)
                tls.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nok\n")


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True

    def handle_error(self, request, client_address):
        log("error", client="%s:%d" % client_address, error=repr(sys.exc_info()[1]))


Server(("0.0.0.0", 18443), Handler).serve_forever()
