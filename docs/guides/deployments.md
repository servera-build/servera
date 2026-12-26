# Deployments

A service's **Deployments** lists everything that was deployed, newest first, and is where an older
one is put back. Each is called by its commit's subject, its image, or the note its changes were deployed
with ([changes](changes.md)); where the code is the one that ran before, by what it changed: `Port 9999`,
`GREETING added`, or `index.ts +3 −1` for a [function](functions.md).

The live one has a green dot. One that failed says why, in red until a newer one is live; one that was
[held back](first-visitor.md) says it in amber.

## One deployment

Press a row to open it:

- **How it is**: Building, Deploying, Live, or what went wrong. Under it, for a failure, what the app
  printed last and a button to the setting that mends it, such as **Raise Memory** or **Edit
  Variables**. [When a deploy does not go live](troubleshooting.md) goes through the usual ones.
- **Its steps** and how long each took: Build (Pull for an image), Pre-Deploy when the service has
  such a command or its `Procfile` a [`release:` line](languages.md#a-release-line-in-the-procfile), Start until the containers run, Check until they pass their
  [health check](health-checks.md) and the service's addresses lead to them. A press on a step goes to its part of the log.
- **Its log**, from the clone or pull to the last line, with a red bar beside errors. It follows new
  lines and stops while you read further up. `/` searches it; the ⋯ menu downloads it.

**Settings Used…** in the ⋯ menu lists the settings it ran with, and what they are today where that
differs.

## Again, or back

What the ⋯ menu offers depends on the deployment:

| In the ⋯ menu | Code or image | Settings and variables |
| --- | --- | --- |
| **Redeploy**, for the live one and one that failed | this deployment's | today's |
| **Put This One Back**, for one that was live before | this deployment's | as they were |
| **Deploy Anyway**, for one that was [held back](first-visitor.md#deploy-it-anyway) | this deployment's | its settings, today's variables |
| **Deploy Latest Commit**, where a push does not deploy by itself | the newest of the branch | today's |

What a [request](cron-jobs.md#requests) sends counts as a setting: **Redeploy** sends the one of today.

**Put This One Back** takes the service back whole: its settings and its own variables are the saved
ones again, so the next deploy does not undo it. Changes that wait for a deploy are lost, so it asks
first when there are any. Shared variables and those of other services stay as they are. The new
deployment is called **Put back:** and the name of the one it brings back, or its time when that one was
[sent as a folder](drop-a-folder.md#the-same-folder-again) without a message. A newer image is under
the service's Settings → Source ([images](images.md)).

**Cancel** stops one that is on its way; the one that is live stays. **Stop…**, in the menu of the
service's Overview, takes the live one offline until the service is started again.
