# Nightly backup checks

Roll out the platform binary as usual. The next scheduled run uses the new wording. No configuration or permission changes are needed.

Check the journals for carlos-restore-verify.service and carlos-hibernate-verify.service. UNKNOWN means the backup restored cleanly but the check could not tell whether it includes the latest writes. The summary counts these backups separately.

NOT BEHIND means the backup restored and its SQLite change counter was at least as high as the live file’s. It does not prove that the backup contains the latest writes or even that the files belong to the same database. A replacement database can have the same counter. BEHIND means the backup’s counter was lower and the live file had been quiet for more than 15 minutes.

Every database can show UNKNOWN on the first night and on later runs. Common reasons include an unreadable live file, SQLite writes in the write-ahead log, recent writes and a lease held elsewhere. A stopped backup can still go undetected in these cases.

UNKNOWN alone leaves the service successful and sends no alert. A failed restore or a known stale backup still fails the service. Existing alerts for agent-managed backups and the published restore results are unchanged.

To roll back, restore the previous platform binary. The next run will again label clean restores with unknown freshness as ok.

## Sleeping instances

MATCHES means the restored copy matched the committed pages of the sleeping database at the time of the check. DIFFERS fails the check and raises the existing stale backup alert. The comparison can catch changes made by another service while the instance was asleep.

A difference can fail on the first night if the live database and its write-ahead log have been quiet for 15 minutes before the check. A more recent write leaves freshness unknown. If the sleeping database differs from the same backup again the next night, the check fails even after recent writes.

The check skips the image comparison if it cannot establish that the instance sleeps on this box, if the files change during the check or if it cannot read a consistent image. The existing counter check still applies where the box holds the lease.

The next scheduled run after the binary update can flag existing differences. No new permissions or configuration are needed. Rolling back the binary stops the image comparison and leaves the earlier restore and counter checks in place.
