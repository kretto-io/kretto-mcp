# Artifact Hub repository metadata

Artifact Hub verifies that the chart repository `kretto-mcp` belongs to this publisher: the file
`kretto-mcp.yml` (`repositoryID: <id>`) is published once per OCI namespace as an OCI artifact
tagged `artifacthub.io`; the tag is not a chart version, so it does not show up as an installable
version. The ID is the `repository_id` that Artifact Hub issued when the repository
(`oci://ghcr.io/kretto-io/charts/kretto-mcp`, kind Helm) was registered.

Publish it once — repeat only if the repository ID changes:

```bash
cd charts/artifacthub
oras login ghcr.io -u <user>   # PAT with write:packages
oras push "ghcr.io/kretto-io/charts/kretto-mcp:artifacthub.io" \
  --config /dev/null:application/vnd.cncf.artifacthub.config.v1+yaml \
  "kretto-mcp.yml:application/vnd.cncf.artifacthub.repository-metadata.layer.v1.yaml"
```

Artifact Hub picks the file up on the next repository processing run (~30 min); the repository then
gets the "Verified publisher" badge (`verified_publisher: true` in the package API).
