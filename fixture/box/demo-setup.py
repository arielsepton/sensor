"""Stands in for the Box Operator: gives a new pod the newest policy of the hub."""

import json
import os
import pathlib
import urllib.request

with urllib.request.urlopen("http://policies.boxes:8080/revisions.json", timeout=10) as response:
    revision = json.load(response)[-1]
folder = pathlib.Path("/box")
policy = folder / revision["fileName"]
policy.write_text(revision["text"])
config = pathlib.Path("/fixture/demo.toml").read_text()
for name, value in {**os.environ, "POLICY": str(policy)}.items():
    config = config.replace(f"@{name}@", value)
if os.environ["SILENT"] == "True":
    config = config[: config.index("[telemetry.hub]")]
(folder / "box.toml").write_text(config)
print(revision["fileName"])
