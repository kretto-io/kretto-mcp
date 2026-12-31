# Artifact Hub repository metadata

Artifact Hub verifies that a chart repository belongs to the publisher: the file `kretto-mcp.yml`
(`repositoryID: <id>`) is published once per OCI namespace as an OCI artifact tagged
`artifacthub.io`; the tag is not a chart version, so it does not show up as an installable version.

The file is **not in the tree**: the ID is issued by Artifact Hub when the repository is registered,
so a value copied from another repository (for example kretto) would be wrong. The order is:

1. Register the repository in Artifact Hub (kind Helm, URL `oci://ghcr.io/kretto-io/charts`) after
   the first chart release is pushed; the repository ID is shown on the repository page.
2. Create `charts/artifacthub/kretto-mcp.yml` with that ID:

   ```yaml
   repositoryID: <the Artifact Hub repository id>
   ```

3. Push the metadata:

   ```bash
   cd charts/artifacthub
   oras login ghcr.io -u <user>   # PAT with write:packages
   oras push "ghcr.io/kretto-io/charts/kretto-mcp:artifacthub.io" \
     --config /dev/null:application/vnd.cncf.artifacthub.config.v1+yaml \
     "kretto-mcp.yml:application/vnd.cncf.artifacthub.repository-metadata.layer.v1.yaml"
   ```

Artifact Hub picks the file up on the next repository processing run (~30 min).
