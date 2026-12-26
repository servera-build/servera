# When a deploy does not go live

A deployment that fails leaves the version that was live serving, and says what went wrong. (A service with a
volume is away for a moment: its old version stops before the new one starts, and is started again when
that fails.) Open the service's **Deployments** and press the red row. It shows

- **what happened**, in one sentence, such as **The build failed**;
- **the last line the app printed**, when it got that far;
- **a button to the setting that mends it**, for most failures;
- **the log**, from the clone to the last line, with a red bar beside errors.

The usual sentences, in the order a deployment meets them:

| It says | Go to |
|---|---|
| The build failed, The build could not be planned, Servera cannot tell how to build this app, There is no … in the repository, The repository cannot be read | [The build fails](#the-build-fails) |
| The image cannot be pulled, There is no `<image>`, The image does not run on this server's processor, … refused the saved password, … lets no more be pulled for now | [The image cannot be pulled](#the-image-cannot-be-pulled) |
| It stopped while starting, It keeps stopping while it starts, It finished at once, The container could not start, The pre-deploy command failed, This image has no shell | [The app stops while it starts](#the-app-stops-while-it-starts) |
| Nothing answers on port 8080 | [Nothing answers on the port](#nothing-answers-on-the-port) |
| It never passed its health check, Nothing answered at `<path>`, It was not ready in time | [The health check never passes](#the-health-check-never-passes) |
| It stopped by itself | [The app stops later](#the-app-stops-later) |
| It ran out of memory, The server's disk is full | [It runs out of memory](#it-runs-out-of-memory) |
| Live, but the address shows nothing | [The domain does not answer](#the-domain-does-not-answer) |
| A variable cannot be resolved; or live, but it cannot reach its database or another service | [A service cannot reach another](#a-service-cannot-reach-another) |
| Held back | [Held back](#held-back) |

From a terminal, in a [linked directory](cli.md#link-a-directory), `servera logs --latest` prints the build
and the log of the newest deployment, also after a failure. The commands below that begin with `servera ssh`
also work without the CLI: type what follows `--` in **Terminal**, in the service's ⋯ menu. They need a
running container.

Once it is mended, deploy again. **Redeploy** on the failed deployment takes today's variables and settings, but the
same commit, root directory and image. For a new commit, push it or choose **Deploy Latest Commit**; after a change
under Settings → Source, press **Deploy** ([again, or back](deployments.md#again-or-back)).

## The build fails

Press **Build** among the deployment's steps to get to its part of the log. The first error is the one to
mend; what follows it is often only its result.

- **The build failed**, with a command and its exit code: that command does not work in a clean
  copy of your repository either. Usual reasons are a file that is not committed, a lock file that does not
  match `package.json`, or another language version than on your computer.
  [Pin the version](languages.md#rules-for-every-app) and commit the lock file.
- **Servera cannot tell how to build this app**: there is no Dockerfile, and Railpack found no language
  it knows in the folder. In a repository with several apps, set the **Root directory** to the app's
  folder. Otherwise add a Dockerfile, or set the build and start commands.
- **There is no Dockerfile in the repository**, or no such folder: the path is read from the
  [root directory](builds.md#root-directory), and upper and lower case count.
- **It was built another way than you meant.** Left on Automatic, a `Dockerfile` at the configured path is
  used, and Railpack without one. The **Builder** in Settings → Source → Advanced lets you decide; a
  `railway.json` in the repository overrides it ([builds](builds.md)).
- **The repository cannot be read**: it is private or does not exist. **Give Access** leads to Settings →
  Sources, where the account that may read it is added.
- **It cannot reach the database.** A build reaches the internet, but none of your services. Put
  migrations in the **pre-deploy command**, which runs beside them.
- **A command was killed (exit code 137)**: the server had too little memory for the build. Build on a
  [build server](builds.md#on-a-build-server), or on a larger one.

A build that keeps using something old can be made from nothing: empty the
[build cache](builds.md#build-cache) on the server that builds, then choose **Redeploy** in the
deployment's ⋯ menu. The next build of every service there takes longer.

```bash
docker exec servera-buildkit buildctl prune
```

## The image cannot be pulled

- **There is no `<image>`**: the name or the tag has a typing mistake, or the tag was removed.
- **The image cannot be pulled**, because it is private or does not exist: give Servera an account for its
  registry ([images](images.md)).
- **The registry refused the saved password**: enter a new one under Settings → Sources.
- **The registry lets no more be pulled for now**: Docker Hub limits how much is pulled without an account. Wait
  a while, or add one under Settings → Sources.
- **The image does not run on this server's processor**: it was built for `amd64` only and the server is
  `arm64`, or the other way round. Build it for both, or use another tag:

```bash
docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/example/app:1.0 --push .
```

## The app stops while it starts

The build is fine and the program ends by itself. The last line it printed is under the title, and the
rest is in the log.

- **A variable is missing.** Most apps name it in that line. Add it under **Variables**; a `.env` file on
  your computer is not in the repository, so its values have to be added here once.
- **The start command is wrong.** `not found` in the last line, or exit code 127, means that there is no
  such program in the image. Set the **Start command** in Settings → Running, or leave it empty to use the
  image's own.
- **It finished at once** (exit code 0): the command did its work and ended, as `npm run build` or a
  server that goes to the background does. Start the server itself, in the foreground. A task that is
  meant to end is a [cron job](cron-jobs.md).
- **This image has no shell, so it cannot run a start command**, or a pre-deploy command: both run with
  `/bin/sh`. Leave that command empty, or use a variant of the image that has a shell. To give the image's
  program arguments without one, write them as a list: `command` in a
  [Compose file](compose.md#what-becomes-what), or `startArgs` in
  [`servera.ts`](config-as-code.md#a-command-without-a-shell). If it is a list already, its server runs an
  older version of Servera, which still gives lists to a shell: **Update Servers** under Settings → Updates,
  then deploy again.
- **The pre-deploy command failed**: the app was not started at all. Its output is under **Pre-Deploy** in
  the log.

## The app stops later

It was live, and then **It stopped by itself**. With an error, the reason is in the service's **Logs**.

**It ended without an error, so it was not started again**: the program finished with exit code 0, as a queue worker does
that has a limit of time or jobs (`queue:work --max-time`). With the restart policy **On failure**, only an error starts
it again. **Change Restart Policy** leads to the setting: choose **Always**, and deploy.

## Nothing answers on the port

The app runs, but not where Servera asks for it. A service with a domain has to accept connections on its
port: the one in Settings → Networking → **Port**. Left empty, it is the `PORT` variable, the service's own or a
shared one, else, for a ready-made image, the port that image exposes, else 8080. The app gets it as `PORT`, unless
there is such a variable.

A service that Servera set up from a folder or repository with a Dockerfile can have a `PORT` variable you did not
add: it is the port of the `EXPOSE` line at that time. A deployment does not read that line again, so after
changing it, change `PORT` too.

- **The port in the settings and a `PORT` variable differ.** Requests go to the first and the app listens on the
  second. Remove one of them.
- **It listens on another port.** When Servera can see which, the deployment says so, and **Use Port 3000**
  sets it and deploys again. An app of your own does better to read `PORT`:

```js
app.listen(process.env.PORT || 3000, '0.0.0.0')
```

- **It listens on `localhost` only.** Its log looks right (`Listening on http://127.0.0.1:8080`), but nobody
  outside the container can reach it. Listen on `0.0.0.0`. Many servers have an option for it:

```bash
uvicorn main:app --host 0.0.0.0 --port $PORT
```

- **It needs longer than it gets.** A first start that fills a database can take minutes. Raise **Give up
  after** in Settings → Running → Health check; it is 300 seconds by default.

## The health check never passes

The port answers, but the [health check](health-checks.md) you set does not. The deployment says what the
last try met.

- **`/health` answered 404**: the app has no such page. Correct the path, or choose **Automatic** in Settings →
  Running → Health check: then an open port is enough.
- **It answered 401 or 403**: the page asks for a sign-in. Use one that does not.
- **It answered 400 or 403, and the page needs no sign-in**: the app accepts only host names it knows
  (`ALLOWED_HOSTS` in Django, `config.hosts` in Rails), and the check asks by the container's name. Let the health
  path through for every host.
- **It answered 500 or 503**: the app runs and reports a problem, often a database it cannot reach. Its log
  says which.
- **Nothing answered at `/health`**: the page takes longer than 5 seconds. Keep it cheap: it should not call
  other services.
- **A command ended with another code than 0**: run it in the container to see what it prints.
- **It was not ready in time**: often a command that takes longer than its 10 seconds.

A redirect counts as healthy.

Try the page in the container of the version that is live, or on your own computer, with
your app's port:

```bash
servera ssh -- wget -qO- http://127.0.0.1:8080/health
```

(`curl -i` where the image has curl instead of wget.)

## It runs out of memory

**It ran out of memory** means that the app wanted more than the service's limit and was killed. **Raise
Memory** leads to the limit, in Settings → Scale. **Memory** on the Overview shows whether it grows slowly (a
leak, which a higher limit only delays) or needs that much from the start.

A live app that is killed is started again, as its restart policy says (up to 10 times by default), before
the deployment says this. One that is killed again and again while it starts can say **It keeps stopping
while it starts** instead, with no error in its log, because it had no time to print one. Raise the limit
and deploy again to see whether that was it.

A service without a limit can use all the memory its server has. Give the one that takes too much a limit, or
move one to another server.

Node.js can end before the limit is reached, with `JavaScript heap out of memory` in the log: it gives its heap
only about half of it. A variable raises that, here to three quarters of a limit of 1 GB:

```bash
NODE_OPTIONS=--max-old-space-size=768
```

**The server's disk is full** is another matter: nothing can be built or pulled until there is room.
Emptying the [build cache](builds.md#build-cache) is the quickest way to make some.

## The domain does not answer

The deployment is live, so look at the domain: Settings → Networking of the service shows its state, and
**Set Up** the record it needs. What each state means is in [the domains guide](domains.md#what-the-states-mean).

- **No DNS record** or **Points elsewhere**: create or correct the record at your DNS provider. Ask a public
  resolver what it is now; your own computer may remember the old answer:

```bash
dig +short app.example.com @1.1.1.1
```

- **Waiting for certificate**: open the address once with `https://`. The certificate is requested by that
  visit and needs ports 80 and 443 of the server open to the internet.
- **Behind Cloudflare proxy**: your server does not answer through Cloudflare. Check that the record leads to it, and
  set Cloudflare's SSL/TLS mode to **Full (strict)**. Too many redirects in the browser is that mode on Flexible. If no
  certificate is issued, set the record to **DNS only** until the domain is live.
- **The page says Not Answering**: the domain is fine, and the app does not accept requests or its server is
  offline. See [the port](#nothing-answers-on-the-port), the log, and **Servers**.
- **The page says Nothing Is Here Yet**: no service is deployed at that address. The domain is on another
  service or environment, or none of its deployments has gone live yet.
- **There is no address at all**: a service that answered nothing when it went live did not get one. **Generate
  Domain** on its Overview adds it.

## A service cannot reach another

Services of one environment reach each other by their private names, without a domain. When the log says
`ECONNREFUSED`, `ENOTFOUND` or `could not translate host name`:

- **It uses `localhost`.** Inside a container that is the container itself. Use a
  [reference](variables.md#references) to the other service, which stays right when a password or a name
  changes:

```bash
DATABASE_URL=${{Postgres.DATABASE_URL}}
API_URL=http://${{api.SERVERA_PRIVATE_DOMAIN}}:8080
```

- **The port is missing, or it says `https`.** A private name leads straight to the app: write the port the app
  listens on, and `http`.
- **The reference is empty.** One to something that does not exist becomes empty; the variable then says so in
  amber under **Variables**.
- **A variable cannot be resolved**: a stored value could not be read, of this service, of another one in the
  environment, or a shared one. Enter the one it names again. A wrong reference does not cause this.
- **The variable was changed and not deployed.** A change arrives with the next deployment.
- **The other service listens on `localhost` only.** It has to listen on `0.0.0.0` for its neighbours too.
- **They are in different projects or environments.** Private names work inside one environment.

See what the app was really given:

```bash
servera ssh -- printenv API_URL
```

## Held back

An amber **Held back** means that the new version started and Servera did not switch to it. It opened the app's
pages first, and found one that worked before and is broken now, or a secret that everybody could read. Take such
a secret out of the page before anything else. [The first visitor](first-visitor.md#what-holds-a-version-back)
explains what is looked at, and how to deploy a version all the same.

## Still stuck

Choose **Redeploy** once: a registry or a package server that was away for a minute is back by then. If the
same happens again, [ask in Discussions](https://github.com/servera-build/servera/discussions/new?category=q-a)
with the sentence, the last twenty lines of the log without your secrets, and how the service is built
(Dockerfile, Railpack or an image). If Servera itself is at fault,
[open an issue](https://github.com/servera-build/servera/issues).
