# CLI request (draft, not posted)

Post as an amadan discussion on the carlos CLI repo.

## Title

`carlos instances create --restore`

## Body

The platform can now bring back a deleted instance with the data it had
(carlos/platform #658, branch `design-instance-restore-658`). The CLI needs a
flag to ask for it.

Add `--restore` (boolean, default false) to `carlos instances create`. When
set, send `"restore": true` in the body of
`POST /api/cli/apps/{account}/{app}/instances`. The response gains
`"restore": true` when the restore was accepted; print that the instance was
restored rather than newly created. It confirms acceptance only, not that a
wake or data recovery has completed.

Without the flag, a create on a host that has held data is refused. The
refusal often suggests `--restore`, but the leftover-data refusal can answer
first without mentioning it.

Help text for the flag:

> Deleting an instance keeps its database. To bring the instance back with
> that data, create it again on the same host with `--restore`.

Example:

```sh
carlos instances create --app jam --host acme.jam.bab.oncarlos.com --restore
```
