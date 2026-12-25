"""An OTLP receiver that fails twice, and then prints each log record as one line of JSON."""

import http.server
import json

FAILURES = 2


def value(wrapped):
    kind, content = next(iter(wrapped.items()))
    if kind == "intValue":
        return int(content)
    if kind == "arrayValue":
        return [value(v) for v in content.get("values", [])]
    return content


def attributes(pairs):
    return {pair["key"]: value(pair["value"]) for pair in pairs}


class Collector(http.server.BaseHTTPRequestHandler):
    failed = 0

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if Collector.failed < FAILURES:
            Collector.failed += 1
            self.answer(503)
            return
        for resource in body["resourceLogs"]:
            for scope in resource["scopeLogs"]:
                for record in scope["logRecords"]:
                    line = attributes(resource["resource"]["attributes"]) | attributes(record["attributes"])
                    print(json.dumps({"scope": scope["scope"]["name"]} | line), flush=True)
        self.answer(200)

    def answer(self, status):
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *_):
        pass


http.server.HTTPServer(("", 4318), Collector).serve_forever()
