# Nearest-region never-reuse: approved copy

Approved by Paul in copy review on 2026-10-26, unedited. Apply verbatim; `<host>` and `<target>` are placeholders.

- **S1**: <host> is in use or has held an app's data before, so it can't be created. Choose another address.
- **S2**: Could not check whether <host> is free. Try again.
- **S3**: An app's placement can't be changed once it exists.
- **S4**: New instances can't be created on <target> yet. Choose another region.
- **S5**: New instances can't be created right now. Try again later.
- **S6**: <host>: not migrated. Its destination record is gone, and recreating it would reuse a hostname that held data.
- **S7**: Moves and placement are paused for maintenance. Try again later.
- **S8**: New instances can't be created during maintenance. Try again in a few minutes.
