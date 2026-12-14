# Nightly backup checks

Roll out the platform binary as usual. The next scheduled run uses the new wording. No configuration or permission changes are needed.

Check the journals for carlos-restore-verify.service and carlos-hibernate-verify.service. UNKNOWN means the backup restored cleanly but the check could not tell whether it includes the latest writes. The summary counts these backups separately.

NOT BEHIND means the backup restored and its SQLite change counter was at least as high as the live file’s. It does not prove that the backup contains the latest writes or even that the files belong to the same database. A replacement database can have the same counter. BEHIND means the backup’s counter was lower and the live file had been quiet for more than 15 minutes.

Every database can show UNKNOWN on the first night and on later runs. Common reasons include an unreadable live file, SQLite writes in the write-ahead log, recent writes and a lease held elsewhere. A stopped backup can still go undetected in these cases.

UNKNOWN alone leaves the service successful and sends no alert. A failed restore or a known stale backup still fails the service. Existing alerts for agent-managed backups and the published restore results are unchanged.

To roll back, restore the previous platform binary. The next run will again label clean restores with unknown freshness as ok.
