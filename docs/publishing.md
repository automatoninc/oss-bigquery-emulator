# Publishing the image

The `image` workflow builds a multi-architecture image (linux/amd64 and linux/arm64) and pushes it to
`ghcr.io/<owner>/<repository>`, where `<owner>/<repository>` is the repository that runs the workflow.

| Trigger | Tags pushed |
| ------- | ----------- |
| Push to `main` | `edge` and `sha-<short commit>` |
| Push of a tag `vX.Y.Z` | `X.Y.Z` and `X.Y`. A prerelease tag such as `vX.Y.Z-rc.1` pushes only the full version |
| Manual run (`workflow_dispatch`) on `main` | `edge` and `sha-<short commit>` |
| Manual run on a tag | The tags of that tag |
| Manual run on any other branch | `sha-<short commit>` only |

Each image carries a build-provenance attestation when the repository is public. The workflow skips the attestation
for a private or internal repository.

## Release an image

```sh
git tag v0.9.0
git push origin v0.9.0
```

`edge` is the latest commit on `main`. The workflow builds and pushes it without running the tests, and a newer push moves the tag, so pin `sha-<short commit>` or a version tag when you need a fixed image. A new push to a ref cancels the build that is still running for it.

## Use the image

```sh
docker run -p 9050:9050 -p 9060:9060 ghcr.io/<owner>/<repository>:<tag> --project=test
```

Pulling the image needs `docker login ghcr.io` with a token that has `read:packages`, unless the organization's package
settings make the package public. A package inherits the visibility of its repository, and an internal repository
publishes an internal package.
