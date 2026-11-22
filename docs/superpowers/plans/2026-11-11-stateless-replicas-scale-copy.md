# Stateless replicas at production scale: copy deck

Copy for #892 (spec `docs/superpowers/specs/2026-11-11-stateless-replicas-production-scale-design.md`).
Use the rootfs copy deck's id/file/text/status format. No em dashes. Examples
use shop and example.com. Rows are approved by delegation (a Luna pass) and
listed for Paul's copy review; his edits replace them verbatim.

## S1: CARLOS_MEMORY_MIB

| id | file | text | status |
|---|---|---|---|
| PS-1-C01 | docs/site/rootfs.md | CARLOS_MEMORY_MIB is the memory limit, in MiB, that web and each worker start with. For example, it is 2048 at the xlarge size. Use it to choose how many processes to start, such as Puma workers. Release, carlos run and consoles do not get this variable. | approved by delegation (Luna pass, gpt-5.6-luna, 2026-11-11; brief and result in docs/superpowers/notes/LUNA-COPY-BRIEF-STATELESS-SCALE-S1.md); for Paul's copy review |
