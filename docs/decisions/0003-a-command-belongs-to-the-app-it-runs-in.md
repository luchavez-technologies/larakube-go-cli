# 0003: A command belongs to the app it runs in

**Status:** Accepted

## Context

`larakube app run` can take half an hour, such as an import or a database migration. Kept on one connection, as `kubectl exec` does it, the output and the result are lost when that connection drops: a laptop closes, or LaraKube Cloud gets an update. Running it again is not safe.

## Decision

- The command is started in the app's own container and let go. What it prints and how it ended go to a folder in the container's temporary files.
- Every run has an ID. Starting an ID that was used before starts nothing, so whoever is unsure may ask again.
- Following a run, reading it later and stopping it all look at that folder.
- Something in the container watches the run: it stops it when its time is up or when asked, with everything it started, and keeps the output under 5 MB.
- A container that restarts takes its commands with it. That is reported as such, and nothing is started again.
- What a container answers is read with a limit. Whoever rents a space can change what answers there.

## Consequences

- The image needs a shell and a folder it can write to. So do most commands people run.
- Old runs are removed from the folder when a new one starts, after about two hours.
- The scripts are plain `sh`, for images with little in them. Tests run them in a shell, without a container.
- An app that is updated while a command runs stops that command when its old container goes away.
