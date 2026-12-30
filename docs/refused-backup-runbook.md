# When a restore would leave out newer files

This page is for operators. Use it when an instance stays stopped and the page or the log says its backup holds newer files that a restore would leave out.

## What happened

A restore starts at the newest snapshot and reads the uploads after it. Here the backup also holds files that were made later than that snapshot but are not numbered above it. A restore would never read them, so it could bring back an older database with no error. The platform refuses that restore, and the instance stays stopped until somebody decides.

There are two ways a backup gets like this:

- **Two boxes wrote it.** A box was lost after it wrote a snapshot but before it had uploaded everything the snapshot covers, and the next box used the same numbers. Then the backup holds the work of both, and a restore gives only one.
- **One box wrote it, and its clock was set back** by more than five seconds around the snapshot. Then nothing is wrong with the backup.

Nothing in the backup proves which it was. That is why no command lets the start through.

## What to do

1. **Leave the instance as it is.** If it is running, don't restart, stop or move it: its box may have the only whole copy of the database. If it is stopped, leave it stopped. A start that is refused for this changes neither the backup's own files nor the box's copy of the database.

2. **Keep everything.** Don't delete, move or rename a backup file, and don't touch the files on the boxes it ran on. Don't move a folder there either: on some boxes one folder holds other instances too.

3. **Copy the backup aside.** Two cases go to the engineers straight away, without the commands below:

    - the page or the log named a folder under `moves/`. A move was landing, and the commands look at the instance's own folder, not at that one.
    - the fleet is one that a customer manages. The box can't write or read `set-aside/` there.

    Otherwise do this soon, because the bucket keeps older versions of its files for a few days at most, and an engineer needs them and a copy that nothing changes. On a high-availability instance the start that was refused may have written over what the lock file said about the last clean stop. Then only an older version of that file may still say it. On a box, open a shell as the carlos user, with the box's own settings:

        sudo systemd-run --pty --wait --collect -p User=carlos -p EnvironmentFile=/etc/carlos/host.env /bin/bash

    Then make the copy, under a name that nothing uses yet:

        HOST=<host>
        BACKUP=$(/opt/carlos/carlos ops allow-start "$HOST" | sed -n '1s,^.*(s3://\(.*\))$,\1,p')
        ASIDE=set-aside/$HOST-$(date -u +%Y%m%dT%H%M%SZ)
        aws s3 cp --recursive --copy-props metadata-directive "s3://${BACKUP:?}/" "s3://${BACKUP%%/*}/$ASIDE/"
        /opt/carlos/carlos ops allow-start "$HOST" --copy "$ASIDE"

    The last command should say **the copy is whole**. It compares names and sizes, not what is in the files. If it doesn't say so:

    - If the instance is running, it goes on uploading, so the copy can lack the newest files. Don't make another one.
    - If it isn't running, run the whole block once more, which makes another copy under another new name.
    - If that doesn't help either, or the block stops before it copies anything, leave everything as it is and go on to step 4.

4. **Call the platform's engineers.** Do it the same day. Give them the host, the name of every copy and everything the commands printed. It shows who holds the instance's lock, which files a start would leave out, and what they show about who wrote them. It never says that a start is safe. A line that starts with STOP says what more is missing or damaged, or couldn't be checked.

    - If the instance is running, a STOP that says uploads are missing can come from files it was making just then. Run the command once more, and give them both answers.
    - If the command ends with an error and no STOP, give them the error. Often the storage couldn't be read, and then it says nothing about the backup.

If the command says that there is nothing to allow, no start is refused for this reason any more. If the instance still doesn't start, tell the engineers so.

Nothing cleans up `set-aside/`, and deleting the instance doesn't delete it. The engineers say when a copy may go.

## Reading an earlier moment

`carlos db pull --at` is refused for every time while the backup shows that two boxes used the same numbers, also after a later snapshot has repaired it. Nothing in the backup says which files belonged together at an earlier moment. This refuses some times that would have been fine.

Run `carlos db pull` without `--at` for the newest copy. If that is refused too, or only an earlier moment will do, call an engineer.

If earlier times stop being refused later, that doesn't make them safe: clean-up may have removed the files that showed the problem. For a time before or soon after the loss, ask an engineer first.
