#!/usr/bin/env python3
"""Generate writable ARM projections from the pinned stable API definitions.

This is a development-time generator. The MCP server never fetches a schema.
Source content hashes in the output make upstream drift reviewable.
"""
import hashlib
import json
from pathlib import Path
import urllib.parse
import urllib.request

BASE = "https://raw.githubusercontent.com/Azure/azure-rest-api-specs/main/specification/containerservice/resource-manager/Microsoft.ContainerService/aks/stable/2024-10-01/managedClusters.json"
FLEET = "https://raw.githubusercontent.com/Azure/azure-rest-api-specs/main/specification/containerservice/resource-manager/Microsoft.ContainerService/fleet/stable/2024-04-01/fleets.json"
DOCUMENTS = {}


def document(url):
    if url not in DOCUMENTS:
        raw = urllib.request.urlopen(url, timeout=30).read()
        DOCUMENTS[url] = (json.loads(raw), hashlib.sha256(raw).hexdigest())
    return DOCUMENTS[url][0]


def shape(schema, url, depth=0):
    if depth > 64:
        raise ValueError("recursive ARM schema")
    if schema.get("readOnly") or ("x-ms-mutability" in schema and not {"create", "update"}.intersection(schema["x-ms-mutability"])):
        return None
    result = {}
    if "$ref" in schema:
        target = urllib.parse.urljoin(url, schema["$ref"])
        location, fragment = urllib.parse.urldefrag(target)
        referred = document(location)
        for part in fragment.lstrip("/").split("/"):
            referred = referred[part.replace("~1", "/").replace("~0", "~")]
        result = shape(referred, location, depth + 1)
        if result is None:
            return None
    for base in schema.get("allOf", []):
        inherited = shape(base, url, depth + 1)
        if inherited:
            result.setdefault("properties", {}).update(inherited.get("properties", {}))
            result.setdefault("required", []).extend(inherited.get("required", []))
            if "type" in inherited:
                result["type"] = inherited["type"]
    if "type" in schema:
        result["type"] = schema["type"]
    if "properties" in schema:
        props = result.setdefault("properties", {})
        for name, value in schema["properties"].items():
            projected = shape(value, url, depth + 1)
            if projected is not None:
                props[name] = projected
    if "properties" in result:
        result.setdefault("type", "object")
    if "items" in schema:
        result["items"] = shape(schema["items"], url, depth + 1)
    additional = schema.get("additionalProperties")
    if isinstance(additional, dict):
        result["additionalProperties"] = shape(additional, url, depth + 1)
    elif additional is True:
        raise ValueError("untyped additionalProperties requires explicit review")
    required = result.get("required", []) + schema.get("required", [])
    required = sorted(set(required).intersection(result.get("properties", {})))
    if required:
        result["required"] = required
    else:
        result.pop("required", None)
    if not result:
        result = {"type": "object", "properties": {}}
    return result


def main():
    schemas = {name: shape(document(BASE)["definitions"][name], BASE) for name in ("ManagedCluster", "AgentPool")}
    schemas.update({name: shape(document(FLEET)["definitions"][name], FLEET) for name in ("Fleet", "FleetUpdateStrategy", "UpdateRun")})
    output = {"sources": {url: digest for url, (_, digest) in sorted(DOCUMENTS.items())}, "schemas": schemas}
    destination = Path(__file__).resolve().parents[1] / "internal/azureops/write_projection_schema.json"
    destination.write_text(json.dumps(output, sort_keys=True, separators=(",", ":")) + "\n")


if __name__ == "__main__":
    main()
