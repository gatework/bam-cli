# bam-cli

Follow [gatework Go standards (go-standards/STANDARD.md)](https://github.com/gatework/go-standards/blob/v1.2.0/STANDARD.md). Run `make check`.

- Keep BAM changes scoped to the selected configuration and view or parent resource.
- Preflight every selected view before writing. Preview steps and record committed operations and deployment IDs when execution is interrupted.
- Use the released BAM and SSH modules. Keep runtime credentials out of configuration files, tests and output.
- Production acceptance requires evidence from the target BAM and BDDS. Keep fixture tests offline.
