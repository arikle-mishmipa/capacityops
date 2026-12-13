"""Print the digests of a multi-platform OCI image archive (docker buildx -o type=oci).

Usage: oci_digests.py <archive.tar>              -> "index <digest>" and one
                                                    "<os>/<arch> <manifest> <config>" line per platform
       oci_digests.py <archive.tar> <arch>       -> the config digest (image ID) for linux/<arch>
       oci_digests.py --docker-archive <tar>     -> the config digest of a `docker save`
                                                    style archive (as loaded into Kind)
"""
import hashlib
import json
import sys
import tarfile


def blob(tar, digest):
    algo, hexd = digest.split(":", 1)
    return json.load(tar.extractfile(f"blobs/{algo}/{hexd}"))


def platforms(tar, manifests, out):
    for m in manifests:
        mt = m.get("mediaType", "")
        if mt.endswith("image.index.v1+json") or mt.endswith("manifest.list.v2+json"):
            platforms(tar, blob(tar, m["digest"])["manifests"], out)
            continue
        p = m.get("platform", {})
        if p.get("architecture") in (None, "unknown"):
            continue  # attestation manifests
        cfg = blob(tar, m["digest"])["config"]["digest"]
        out.append((f'{p.get("os")}/{p.get("architecture")}', m["digest"], cfg))


def docker_archive_config(path):
    with tarfile.open(path) as tar:
        manifest = json.load(tar.extractfile("manifest.json"))
        data = tar.extractfile(manifest[0]["Config"]).read()
    return "sha256:" + hashlib.sha256(data).hexdigest()


def main():
    if sys.argv[1] == "--docker-archive":
        print(docker_archive_config(sys.argv[2]))
        return 0
    with tarfile.open(sys.argv[1]) as tar:
        index = json.load(tar.extractfile("index.json"))
        top = index["manifests"]
        out = []
        platforms(tar, top, out)
    if len(sys.argv) > 2:
        for plat, _, cfg in out:
            if plat == f"linux/{sys.argv[2]}":
                print(cfg)
                return 0
        return 1
    print("index", top[0]["digest"])
    for plat, man, cfg in out:
        print(plat, man, cfg)
    return 0


if __name__ == "__main__":
    sys.exit(main())
