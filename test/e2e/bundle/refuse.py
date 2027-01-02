import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

address, port, status = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])


class Handler(BaseHTTPRequestHandler):
    def answer(self) -> None:
        print(f"REQUEST {self.command} {self.path}", flush=True)
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    do_GET = do_HEAD = do_POST = do_CONNECT = answer


ThreadingHTTPServer((address, port), Handler).serve_forever()
