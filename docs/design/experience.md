# Servera experience design

This document is the source of truth for how Servera looks, reads and behaves, in the dashboard, the
Mac app and the iPhone app. Every screen, control and sentence should be explainable from it. When
the code and this document disagree, one of them is wrong.

What the Mac and the iPhone app do in their own way (menus, sheets, gestures) is in the apps'
repository, in `docs/design.md`. Everything not named there is the same.

## What Servera is to the person using it

A place where their software lives. They come here to do one of four things:

1. **Ship**: put something new online (an app, a database, a bucket).
2. **Check**: see that everything is fine, quickly, and move on.
3. **Fix**: understand what broke and make it work again.
4. **Change**: adjust a setting, a variable, a domain, a server.

Most visits are *check*. A person who opens Servera and sees "All fine" can close it within three
seconds, sure that it is true.

It should be the simplest tool of its kind, usable by someone who has never run a server and reads
no guide, and the best equipped one. Both hold only if each thing is where one would look for it,
and nothing else is in the way.

## Principles

**Less.** The craft is to say the most with the fewest things on screen. Every other principle
serves this one, and it is the first question asked of any screen: *what is lost if this goes?* If
the answer is nothing, it goes.

**Clarity.** The state of everything is readable at a glance, in words, not only colours. Numbers
come with their unit and their meaning ("18 objects", "deployed 2 hr ago").

**Deference.** The person's apps are the content; Servera's interface is the frame. The palette is
black and white, so the only colour on screen means something. Nothing is decorative.

**Depth.** Each place shows the most important thing first and the rest on request.

**Direct feedback.** Every action answers at once, where it was made. Nothing happens silently,
nothing needs a refresh.

**Forgiveness.** What can be undone is done at once and offered back; what cannot says exactly what
it destroys and what survives. Errors say what happened and what to do next.

**One place for each thing.** A setting lives in one place. The same action has the same name
everywhere.

**Truth.** A screen never says more than was measured. "All fine" is said when it was checked, a
chart is empty where nothing was recorded, and what cannot be read says so.

### Less, in rules

A screen is judged by what is on it, not by what it can do. Everything Servera can do stays within
reach: in a menu, a dialog, Search, or a guide.

1. **Nothing is said twice.** The name, the state, the address of a thing stand once on a screen.
   What the bar, the tab or the row before it already said is not repeated as a title or a caption.
2. **What is well is quiet.** A healthy thing shows its dot and no word. Words, numbers and colour
   come when something is wrong, on its way, or waits for a person.
3. **A number stands only where someone would act on it.** No totals beside headings, no peaks, no
   "of 8 vCPU", no build times in a list.
4. **A setting is its title and its control.** A line under it only where the title alone would
   mislead someone, never to define it. There is no (i): what needs explaining is explained in the
   dialog where it is decided, or in a guide.
5. **A row is one line.** A second one is for a problem, or for what tells two rows apart. What can
   be done to a row is in its menu (⋯), not a line of icons; one action may stand beside it when it
   is what the row is for. A list ends with what can be done to the list: **+ Add …**, and at the end
   of that row its menu. Nothing stands above the list for it.
6. **A heading only when there are two things to tell apart.** One list needs none.
7. **One primary button on a page**, and none where nothing has to be done.
8. **Empty is the row that adds**, and no words. A sentence stands there only when having nothing has
   a consequence ("Files it writes are lost with each deployment").
9. **No key hints in fields and buttons.** They are in menus, tooltips and the ? dialog.
10. **Colour, boxes, icons and lines are cut the same way**: a line is drawn only where space alone
    does not separate; a chart is drawn in the text's colour unless it has to tell series apart.

A change that adds something to a screen takes something away from it. A new ability is a behaviour
first (it happens by itself, or where the person already is) and a new page last. Before one is
added it answers which of the four things it helps with, for whom, and which place it belongs to.

There is no inbox. Something that needs a person is a condition in the one list; something that
happened is a line in Activity. A third kind does not exist.

## One thing on screen

You come closer to what you touch, and step back when you are done
([ADR 0103](../adr/0103-coming-closer.md)). There are three distances, and the window shows one of
them at a time, whole:

```
Everything you have      Projects · Servers · Settings
A project                Services · Logs · Health · Settings
  an app                 Overview · Deployments · Logs · Variables · Settings
  a function             Overview · Code · Deployments · Logs · Variables · Settings
  a database             Overview · Data · Backups · Logs · Settings
  a bucket               Overview · Settings
  a volume               Usage · Backups · Settings
```

A place that a person may not see is not offered: a viewer has no Data and no Variables. Where only one
place is left, as with a database's volume, the bar has no words.

A project's card grows into its map, and a service's card into its page. A deployment and a terminal
are one step closer still. **Back** (the arrow, Escape, the name before it in the bar) returns to
where the thing stands. Nothing lies half over something else: no panel beside the map, no drawer.

### One frame

One bar, 56 px high, the same at every distance and in all three apps. It has no ground and no line of
its own: what lies or scrolls under it fades out as it comes near.

```
logo  Storefront ▾                Services  Logs  Health  Settings            search  +  ● All fine  account
logo  Storefront / api ▾     Overview  Deployments  Logs  Variables  Settings   search  +  ● All fine  account
```

- **On the left, where you are**, as a path of names. The logo leads to all projects and an earlier
  name back to its thing. The last name is a menu of what else is here: other projects, the other
  services. The workspace's name stands only at home, once there is a second workspace or another person, and
  is a menu only where there is another workspace to go to or an invitation; the environment stands after the
  project once there is a second one.
- **In the middle, the places** of what is open, as words. A soft ground lies under the current one
  and travels to the next. 1 to 9 choose them by the order they stand in.
- **On the right, what is always at hand**, the same everywhere: Search (⌘K), Add (⇧⌘K), the state
  control, the account.
- **On a phone** the places float at the foot of the window, where the thumb is, and everywhere but at
  home an arrow back stands in the logo's place. There is room for one name: an environment that is not
  the usual one then stands small under it, and the project's menu holds the environments too. The
  places stand in the middle as long as the names before them are whole, and give it up where these need
  the room; on a tablet that is always. Where there is still too little, the project's name is cut first,
  then the environment's, and what is open last. Below 1280 px a service's path leaves the environment out
  in the same way, and a pull request is its number.
- **A page has no title of its own**: the bar names it.
- **An address that leads to something deleted** says what is not here and has one button to what is: the
  map, the environment the project opens on, all projects. It never shows another thing in its place.

**Search** finds every project, service, page and setting, and does what can be done to them. It is
called Search everywhere, never Find or Command Palette.

A page under the bar is one column in the middle, 720 px wide where it is read or set, 1,120 px where
cards or charts stand side by side, both counted with the 32 px left free at each side, and the whole
window for lines and tables.

### The state control

A dot and a few words: **All fine**, **2 need you**, **Cannot check** ([ADR
0101](../adr/0101-one-state-one-list.md)). On a phone and a tablet it is the dot, with the number while
there is trouble. Where Servera itself does not answer, it says so within a second or two and on every
width in words, and what is on the page stops claiming anything: its dots turn grey and still, clocks
stand, and a service's heading says when Servera last answered. It replaces every other sign of attention: there is no bell, no triangle, no dot on a
tab, no banner and no checklist.

It opens the one list. A row is a dot, one sentence ("api is down") and a quiet line (why, which
project, since when); choosing it leads to where it is mended. What is broken comes first, then what
waits. In a project its own rows come first. A list longer than its place ends in the middle of a row,
which fades. The list is the same on every page: it is about
everything the person keeps.

When nothing needs anyone, it shows the few facts that make "All fine" true, each with a check: "All
14 services online", "All 6 addresses answer", "Newest backup 2 hr ago; last test restore passed on
Sunday", "Every disk has room". A fact that is too old loses its check and says when it was last
seen. Under them stands **one** suggestion, the most useful one, with **Not Now** to put it aside for
30 days. Suggestions never stand beside trouble.

An update of Servera or of an extension also marks the words that lead to it, **Settings** and in it **Updates** or
**Extensions**, with a small blue dot. It comes from the same row, so **Not Now** takes it away too. Nothing else has one.

An agent's question ([ADR 0108](../adr/0108-ask-first.md)) is a row of this list and has a page of its own,
outside the bar like the entrance: what it wants in one sentence, what Servera measured, **Don't Allow** and
**Allow Once**. Opened from the list it has a quiet **Not Now** under them, which is Escape too: back to the
page it was opened on, with the question still in the list.

A dot is green, red (something is broken now, or an agent waits for an answer), amber (something waits) or grey (nobody can say).

### Projects

The page is its projects, and nothing else. Each is a grey pane that shows its **map**: the project
seen from afar, its services where they stand and the lines between them. A project is recognised by
its shape before its name is read. Under the pane stands one line: the name and the one dot that
carries colour, with a word only when there is something to say ("Down", "Deploying", "2 of 6
online"); the dot is green only when everything runs. The name has the room, and the word leaves first.
On the map only trouble has a colour: a failed service has a red edge, one that deploys an amber one; a
stopped one is faint. A map names all of its services, or, where one name has no room, none: the marks
stand alone. Pointing at a service
names it and its state; pressing it goes straight to that service. A finger opens the project, and the
keyboard goes from project to project, not through their services. A project's own picture shows beside its name;
without one there is none, since the same mark on every card says nothing. A right-click on a card,
or a finger held on it, offers what can be done: open it, here or in a new tab, star it, go to its
settings and, for an owner, delete it.

Starred projects stand first, then the ones that changed last. They keep their places while one looks:
the order is made new when one comes back. One or two stand in the middle of the
page; from thirteen on the cards are smaller, so that all are still seen at once, and a phone shows two
a row. There is nothing to sort or filter: Search is one key away. **Recently Deleted** is a quiet line
at the foot, only while something is in it.

### Add

One list starts everything, behind the **+** of the bar (⇧⌘K): at home on `/new` for a new project,
in a project as a dialog. A field on top takes anything: a repository's link, an image's name, a Compose file, a sentence
for a template ("wordpress"). Under it, always in this order:

Git Repository · Folder · Your AI Agent · Database · Template · Container Image · Function · Cron Job · Bucket
· Compose File · Move from Railway · Move from Dokploy (administrators) · Empty Service (at home: Empty Project)

A folder dropped anywhere on the window does what the field would: a dialog says what it becomes, and has
a field for each value that only a person knows. Each choice asks only for what it
cannot work out (an empty project for its name, with one filled in), creates
the thing, deploys it, and opens it on its deployment. The first screen of
a new installation is this page.

### The map

A project's services as cards on a grid of dots that fills the window, arranged freely, and who uses
whom. A deploy is the one thing that comes alive on it.

- **A card** has the logo, the name, one line, and its dot. The line is the most important thing to
  know about the service, one of these in this order: what it is doing ("Building · 0:42"), what is
  wrong ("It ran out of memory", "14 tables disappeared"), what a person should see to, what waits
  ("2 changes"), its address. What is only an idea, like a newer image, is in the state control's list
  and not here.
  A healthy service without an address has only its name. All cards have one height (280 by 80).
- **The pulse** is a pale shape along the foot of a card: the requests of the last hour. A service
  that answers none has none, and it carries no figure.
- **A volume** hangs under its service's card as a strip with its name, and opens like a card.
- **Connections** come from the services' variables: a reference (`${{Postgres.DATABASE_URL}}`,
  directly or through a shared variable) or a private hostname. A dashed, right-angled line leaves and
  enters on the sides that face each other and ends in an arrowhead on the service used. It never runs
  behind a third card, which would seem to be the one it comes from: it goes around, beside the lines
  that lead to another service and on the ones that lead to the same. Pointing at a service lights its
  lines and sets them flowing.
- **A database restored as a new one** stands beside the one it came from.
- **What waits for a deploy** is one pill at the foot of the window: "2 changes", **Review**,
  **Deploy**. It stands at the same place in a service, for that service alone. After a failed deploy,
  when nothing was changed since, it has no Deploy: that would only fail again.
- **Arranging, showing everything and adding** are in the map's own menu (a right-click) and in
  Search. The zoom is a small pill at the bottom left, there only while the pointer is over the map.
- **From further away** a card says less, in letters that can still be read: its logo and name, then
  the name alone, then the logo. One with trouble keeps an edge in its colour, and the name of one with
  changes that wait is blue. Pointing at a card says what it leaves out.
- **A finger** moves the map, wherever it starts. Held on a card or on the ground it opens the menu,
  and going on from there takes the card along.

### A service

**Overview** answers two questions, and when something is wrong a third before them:

1. **How is it?** The state in large words with how long it has held ("Online · 48 min"), and beside
   it what has to be done first (Start, Deploy), **Connect** (a database or a bucket: everything a client
   asks for, a line each with Copy) and a menu (⋯: Redeploy, Stop, Terminal).
2. **What happened?** Only when it is down or its last deployment failed: the reason in words a person can
   act on, the lines of the log that show it, and the button to the very thing that mends it. A Postgres
   whose tables disappeared says so in one line here, with **Open Them Again**, then **Bring Them Back…**.
3. **How do I reach it?** Its addresses, a row each with Copy (a database: its connection string,
   without the password). The private address shows only where there is no public one. An app from a
   template that made its first account has a row with who to sign in as.
4. **How much does it use?** Requests a minute (where it has a domain), CPU and memory: each a word, its
   figure now, a dash while nobody can say, and its line of the last day in the text's colour. The range
   is changed in Health.

Its server, replicas, image and past deployments are in Settings and Deployments.

**Deployments** is one list, newest first: what was deployed (the commit's subject, the image, which
file of a folder that was sent, or what was changed where the code is the same) and when. The live one has the green dot and "Live"; one in
flight is amber with its running time; a failed one says its reason, in red until a newer one is live,
and one that was held back in amber, because nothing broke for anybody ([ADR 0105](../adr/0105-the-first-visitor.md)).
A row's menu has the one thing to do with it, Redeploy, Put This One Back or Cancel, Deploy Anyway where
it was held back, and Copy. Opening one comes a step closer: what
was deployed, its steps with their duration, and its log. Who deployed it and how long each part took
are only there.

**Logs** is lines: time and message, as wide as the window, with a red bar at the left of an error.
The level comes from the line itself, never from the stream it was written to. It follows new lines
by itself and stops while someone reads further up. Apps with a domain switch between **Output** and
**Requests**; downloading is in the menu. An opened line and an opened request have an address.

**Variables** is a list of names and values; values are masked and a click shows one. A reference
shows where it leads: the mark and name of the service it comes from, or the globe of the shared
ones. **Add Variable** stands at its end, with the menu for all of them (editing as text, copying,
showing). What it receives beside them, from the project and from Servera, is one folded row.

**Settings** is one page of rows (below). A field that was changed raises the pill of what
waits for a deploy.

**Terminal** opens from the service's menu and from ⌘K, a step closer over the page. Every key is the
program's, so Control, Shift and Escape together leave it. On a touch screen a row above the keyboard
has Escape, Tab, Control and the arrows. A screen reader can read its lines.

### Health

How the environment does over time: requests, response time, CPU and memory, a chart each, two by two.
One that nothing was measured for is left out. Errors come above them, only when there are any, or when
they cannot be read: silence would say that all is well. Under them **Activity**: what changed and who
changed it, the last few lines, then **Show More**. One range drives everything, chosen from the same menu as in the logs, and it is always
live. **Edit** ends the page's bar: there charts are added, moved and removed, and **Default Charts**
puts the first ones back ([guide](../guides/observability.md)).

Charts draw one line per service in a fixed colour slot (the series palette in `index.css`,
validated for colour-blind separation), one y axis, a legend, and a crosshair listing every value.
**Points stand at their time**, straight lines between them, and a span nobody measured stays empty.
Axes step by round numbers (20, 40, 60 MB; decimals follow the step), clock labels are round and the
last stands at the right end. A line has 1.5 px; the others fade while one is pointed at.

### Logs

One stream for the environment over any range the store keeps: a search field with a small query
language and suggestions, the range, and the lines, each with its time and service. Above them a low
histogram, grey, with errors in red. A stack trace is one message, red and opened as a whole, also where
another service wrote in between. A line opens its detail beside the list; export is in the menu
([guide](../guides/logs.md)).

### Servers

With one server, Servers opens that server. With more, a row each: its name, and CPU, memory and disk
as meters; its state only when it is not simply online. Problems come first. **Add Server** ends the
list. A meter is neutral until something is wrong with what it measures; then it and its figure take the
colour of that problem, amber or red. A busy processor is no problem, and stays grey.

A server's page is its name and address, the three meters (choosing one draws its last day), and what
uses its CPU, memory or disk, the largest first, each with its share of the server: services, the other
containers, and for the disk volumes, images and the build cache. What has no name of its own is one row at
the end. Its system, versions, private address and
disks are under **Details** in its menu, with what can be done with it. One that is offline has no meters: nobody can read them.
A build server says so where others are simply online, and lists what it is building before what runs on it.
What has to do with build servers shows in a service's settings and in Search only once there is one.

### Settings

Settings have one form at every distance, a list of words on the left and the chosen pane beside it.
Servera's own has eight, in this order. The first is open.

| Pane | Holds |
|---|---|
| **You** | Name and picture, email, password, second step, passkeys, where you are signed in; **Agents and Tokens** › |
| **Notifications** | The channels, and what each hears about |
| **Backups** | The copy elsewhere, the recovery kit, Servera's own backup |
| **Domains** | The installation's domain, addresses for new services, Cloudflare |
| **Sources** | One list of Git accounts, Git servers and container registries, with one **Add** |
| **Extensions** | The installed ones, the reviewed ones that are not, and **Install from an Address…**; each opens the page it sends |
| **People** | Members and invitations, the workspace's name and picture; **Administrators** ›, **Sign-In** › and **Activity Log** › |
| **Updates** | The version, what is new, when it may update itself |

An extension's page is data that Servera draws ([ADR 0129](../adr/0129-extensions.md)), with the parts of
every other page. Its standing is the one thing here that explains itself: a blue seal and "Reviewed by
Servera", or an amber sign and "Not reviewed", stand under its name with an (i), and a tooltip says what they
mean on hover, focus and tap. On its other pages and in its dialogs the seal or the sign stands beside its name.

A person without administrator rights sees the panes they can use. A project's settings have the same
form, with two panes: **General** (name, icon, workspace, then the groups **Environments** with the
previews, **Tokens** and **Webhooks**, each ending in what adds one, and Delete Project last) and
**Variables** (the shared ones).

A service's settings are one page: they are few, and which word holds the port is nothing to guess. Its
name and icon come first, then its parts under their names: **Source**, **Networking**, **Running**
(commands, health check, restarts), **Scale** (with its server and its volume), **Alerts**; Delete is
last. An address leads to a part or a row (`?section=networking`). What most services leave alone is
folded under **Advanced** at the end of its part; a value that differs from its default always shows. A
database's page is made the same way.

**Agents and Tokens** is one list because an agent is a token with a name: each with when it was last
used, and at its end **New agent**, whose **Copy Prompt** sets one up, and **Create Token**.

Every pane is built from the same few parts (`web/src/components/Pane.tsx`):

- **A group** is one grey pane with rows in it, hairlines between them, and a heading above it only when
  there are two groups to tell apart. Nothing sits in a pane inside a pane.
- **A setting** is a row: a title on the left, its control on the right. A field saves when it is left
  and says so; there is no Save button for one field.
- **A list** has one line a row; the state in words only when it is not well, with the reason under it.
  A long list shows its first few and "Show 9 More".
- **What a pane rarely needs** (steps for a token, a matrix of workspaces, a history) is in the dialog
  that opens from its row.

Adding or changing something happens in a dialog, whose button can always be pressed: what is wrong then
says so at its field, which takes the focus; forms open filled with what is stored (write-only secrets
stay empty, with a hint that empty keeps them). A dialog has one way out in sight: **Cancel** beside its
button, or, where it has none, the cross. Never both.

### Phones and tablets

The same dashboard on every screen ([ADR 0049](../adr/0049-phones-and-tablets.md)). From 768 px (a
tablet, an unfolded phone turned) it is the laptop's; below it the places float at the foot. The layout
follows the width as it changes, so opening or turning a folding phone moves nothing sideways, and the
map fits the project to the new screen. Nothing zooms in when a field takes focus, and nothing scrolls
sideways.

On a phone the list of settings is a row of words that scrolls sideways, a wide control goes under
what it sets, tables keep their name and status columns and say the rest in a line, and dialogs sit
near the top, as wide as the screen. Without a mouse, what a row shows on hover is always shown, and
keyboard hints are not.

## Flows

### First run

The installer prints a link that carries its token. It opens **Create Your Account**: name, email,
password (with Show). It is the one page with a picture behind it ([brand
guide](../brand.md#the-entrance)); the other pages before signing in are their words alone. Then the
first screen is Add: "Put your first app online". Nothing asks for something the person cannot
answer yet. What an installation should have (a copy of the backups elsewhere, a channel, the
recovery kit) comes as rows of the one list, once there is something to lose.

### When the session ends

The page stays, with everything typed on it. The sign-in comes over the whole window, says "Your session
ended" and has the email already. Once the same person is back, the page is as it was and what they had
pressed is done; what was half typed waits in its field, not saved. For anybody else the page is new.
Nothing typed is written to the browser's storage.

### Ship

Add, one choice, and it deploys. Its page opens on the deployment, where the build streams. The
amber light around the card is the sign of a deploy wherever the service appears, with the running
time beside it. When it is live the ring closes in green and the check draws; when it fails it stops
where it is and turns red with the reason. The words are the same in the card, the toast, a
notification and the phone's Live Activity: "api is deploying", "api is live · 1 min 12 s", "api
failed: it ran out of memory".

### Fix

The one list, the card and the page name the same cause in the same words. The failure card leads
with **what happened** (the reason up to its first full stop on the card, all of it on the page),
shows the lines that prove it, and offers the button to where it is mended, then View Logs and
Redeploy.

### Change

A change is saved at once and applied by **Deploy**; until then the service is blue everywhere it
appears. **Review** lists every change by service, with its running and its saved value, who made it
and when, and **Put Back** for each. A variable's value is a secret and only "Edited"; one that leads to
another service says from which to which. A value edited and put back is no change. Deploy makes them one
change set ([ADR 0056](../adr/0056-change-sets.md)), listed in Activity with its note. **Discard All…**
restores the running deployment's variables and settings and redeploys nothing; shared variables stay,
since every service uses them ([ADR 0018](../adr/0018-deployment-variable-snapshots.md)).

### Domains

A domain says whether it really works, in words, from a real DNS lookup and HTTPS check: **Live**,
**Waiting for certificate**, **Points to Railway**, **Behind Cloudflare proxy**, **No DNS record**.
Anything short of Live is amber (red only when the check itself failed): the domain is not broken,
only not here yet. **Set Up** opens, in place, what was found, the exact record to create (copyable),
the way through Cloudflare when its DNS is there, and **Check Again**. The service's Overview says the
same words beside each address that is not live. ([guide](../guides/domains.md))

### Database

**Data** has a segmented control for **Browse**, **Query** and **Health**. A value is changed in its
cell; a row or a key opens one step closer, as a page with every value in full. Changes are held in
the pill the map has for its own ("3 changes", **Discard**, **Apply**). Query is read-only until
**Allow writes**, which outlines the editor in blue. Health leads with its findings, each with its
button, and the numbers no finding speaks of come after. ([guide](../guides/databases.md))

In Settings, **Version** and **Extensions** are a row each. The version's opens a dialog
with its choices and what happens, step by step, and the steps tick while it runs; what it cannot
begin with (a standby, too little space) is all it says, with the way there. After the switch the old
data has a row of its own, with **Put Back…** and **Finish…**.

### Moving from Railway or Dokploy

Until the move is finished, a pill at the map's top left says how far it is ("Moving from Railway 3 of
5") and opens into the steps, each read from the real state and never ticked by hand. **Switch…** shows
everything that will happen before anything does, and **Move Back…** undoes it. From Dokploy it waits for one
command, which can be shown again until it runs; **Cancel** is no error and is not shown as one.
([Railway](../guides/import-from-railway.md#moving-from-railway-step-by-step),
[Dokploy](../guides/import-from-dokploy.md#switch))

### Delete

What can be put back is deleted after one plain question, which says what goes, which services use it
and that it is kept for a week. The toast has **Put Back**, and Recently Deleted keeps it, with how long
each has left ([ADR 0100](../adr/0100-deleted-things-can-be-put-back.md)). What cannot be put back (Delete for Good, an
installation that keeps nothing) says so and asks for the name.

## Language

`internal/words/words.json` holds the words for states and the way numbers are written, once for the
server, the CLI, the dashboard and the apps. A test in each fails when its copy, or what its
formatters write, differs.

### One word for each thing

| It is called | Not |
|---|---|
| **Online** (a service or a server that is well; "5/5 online") | Running, Healthy, Active, Operational |
| **Live** (the deployment that serves; a domain that works) | Active, Successful |
| **Healthy** (a disk, a backup) | OK, Good |
| **Down** (a service that should serve and does not), **Failed** (a deployment, a run, a backup) | Failing, Error, Unhealthy |
| **Held back** (a new version that did not go live because its pages broke or show a secret); **Deploy Anyway** | Blocked, Rejected, Failed |
| **Stopped** (a service), **Removed** (an older deployment) | Offline (only servers are), Inactive |
| **Not deployed**, **Asleep**, **Idle**, **Scheduled** | No deploys, Sleeping |
| **Cannot reach** (a service whose server is away), **Cannot check** (the state as a whole) | Unknown, N/A |
| **Waiting for Checks** | Waiting for CI |
| **Deployments**; the verb is **Deploy** | Deploys, Releases, Ship |
| **Server** | Node, machine, host |
| **Build server** | Builder, runner, build node |
| **Usage** (CPU, memory, requests over time) | Metrics, Activity |
| **Activity** (what happened in a project), **Activity Log** (in the workspace) | Feed, Audit log |
| **Search** | Find, Command Palette |
| **Put Back** (a deleted thing, a change, an older deployment); **Restore** (a backup) | Undo, Undelete, Roll Back |
| **Sign In**, **Sign Out** | Log in, Unpair |
| **Switch** (moving a domain to here), **Move Back** | Cutover |
| **Access** (what a token or person may do) | Permissions, Scopes |
| **Allow**, **Don't Allow**, **Take Back** (what an agent or a terminal asks), **Ask First** and **Does Not Ask** (a token) | Approve, Deny, Confirm |
| **Page**, **dialog**, **menu** | Panel, inspector, drawer, modal |

### Writing

- **Title Case** for buttons, menu items, tabs, names of places, and titles of pages and dialogs,
  the ones that ask too ("Delete Service?"). **Sentence case** for sentences, headings inside a page,
  labels and placeholders. No articles in buttons ("Add Domain").
- **An ellipsis** on what asks for more before it acts ("Delete Service…"). The button in the dialog
  has the bare verb ("Delete").
- **A line of facts** goes: what, then when, with a middle dot. "Deployed from main · 2 hr ago".
- **A question** names the thing and says what follows: "Stop api?" "It goes offline until it is
  deployed again." **Stop**.
- **Errors** say what happened, then what to do, and wrap instead of being cut. Never only "Error".
- **Empty**: what this place is for, and the first action. An empty list inside a page is one quiet
  line ("No registries").
- **Few words.** No sentence explains a screen, a section or a control that a person can see. What
  really needs an explanation has it in the dialog where it is decided, or in a guide.
- Say "address", not "upstream"; "email", not "e-mail".

### Numbers and times

English words, the day before the month, a 24-hour clock, in every language of the browser. One
function per kind (`web/src/lib/format.ts`, `internal/words`, the apps' `Format.swift`), tested
against the cases in `words.json`.

| Kind | How |
|---|---|
| Ago | Rounded down: just now, 48 min ago, 3 hr ago, yesterday, 5 days ago, then the date (4 Mar 2026). The full time on hover |
| Clock | 14:02, with seconds only in logs. The date once, as the day's line |
| Duration | 0.4 s, 12 s, 2 min 5 s, 1 hr 3 min, 85 days |
| Size | Steps of 1024: 512 B, 3.5 MB, 65 MB. One decimal below ten, none above, never ".0" |
| Share | <0.1%, 3.4%, 12% |
| Response time | 240 ms, 1.3 s |
| Count | 14,310; where there is little room 6.3k |
| Range | In a menu "Last hour", "Last 7 days"; on one chart's own control 1 hr · 24 hr · 7 days |
| Missing | — |

Figures that change have digits of equal width; where a figure is the point, only its changed digits
roll.

## Visual language

### Colour

Black and white. The accent is the opposite of the background: **black in light mode, white in dark
mode**. Primary buttons, selection and focus use it; everything else is greys. The values are the
tokens at the top of `web/src/index.css`; `scripts/sync-design-tokens.py` in the apps' repository
copies them.

| Colour | Means | Never |
|---|---|---|
| Green | It is well: a dot, a check, the ring that closes | A state word, a button |
| Amber | Work is under way (it moves) or a person is waited for (it stands still) | Decoration |
| Red | Broken, or this deletes something | A warning that can wait |
| Blue | Saved, not deployed yet | Information, links, log levels |
| Violet to cyan | Work handed to AI agents, as a thin line or a mark | A state, a fill |

Secondary and tertiary text pass WCAG AA (4.5:1) on every surface they sit on. Hierarchy comes from
size, weight and those two greys; text that has to be read is not faded further.

Logos of technologies keep their official colours (Devicon, MIT, `web/src/assets/logos`), a little
larger than line icons; dark ones are brightened in the dark. The agents have their own marks. A
star is filled in the text's colour.

### Ground, panes, corners, shadows

- **One ground**: white, or black. The page, the bar and the map stand on it; there is no second shade
  behind anything.
- **A pane** (`pane`) is the one kind of box: a quiet grey, corner 20, without a line around it. It
  holds rows, or a project's map. What stands on it (a field, a raised button, a segmented control)
  takes the step that reads on grey by itself, since the tokens change inside `.pane`.
- **What floats is opaque** (`surface`): dialogs, popovers with content, the cards on the map. Glass is
  for what lies over moving things: menus, the pills at the foot of the window.
- **Icons stand bare**: no tile, no tinted circle.
- **Corners**: 5 (the box of a tick, which more would make a circle), 8 (chip), 12 (field, a row's
  highlight), 16 (menu), 20 (card, pane), 28 (dialog). Buttons, tabs, search and everything as high as
  a button are round.
- **Shadows**: `card` (on the map), `raised` (a control on its ground), `float` (menus, pills, toasts),
  `sheet` (dialogs, and a card while it grows). Nothing else has one.

### Type

The system font (SF Pro on Apple platforms, Inter elsewhere), SF Mono for code and values. The steps
are the `--text-*` tokens: micro 12, caption 13, body 14, lead 15, subtitle 16 (a heading inside a
page, semibold), title 20 (a dialog's), heading 28 (how a service is), display 40, hero 56 (the first
screen). No other size.

### Icons

Lucide, 1.75 px strokes, drawn bare at 16 (beside text), 20 (alone, or leading a row) and 28 px (an
empty state); 20, 24 and 28 on the iPhone. The same thing has the same icon in all three apps,
and so has the same act: `components/ui/acts.ts` holds those of leaving, deploying, disconnecting, renaming
and backing up. One arrow leads back, at one place: at the left of the page's title, on a phone in the
bar. A page that the bar leads back from has none of its own.

### Search

There is one search field, round, with the glass before and a cross once something is in it. "/" leads
to it on every page that has one. In a menu it is the first row, without a ground of its own.

### Sizes

| | Web and Mac | iPhone |
|---|---|---|
| A button | 36 (32 in a row, 44 alone on an empty page), and 44 to touch on a touch screen | 50 at the foot, 36 seen and 44 to touch elsewhere |
| A field | 40, corner 12 | 50, corner 12 |
| A row of a pane | 52, and a switch in it is pressed anywhere on it by a finger | 52 |
| The bar | 56 | the system's |

- **One primary button per view**, filled with the accent. Secondary is raised grey, plain is text.
  Red text on a hairline deletes; filled red only in the last question.
- **A main button that cannot be pressed** is `surface-3` with `fg-subtle` text, not a faded black
  slab.
- **Words with a ground that travels** for places, in the bar and in a list of settings. **A segmented
  control** for views of the same data and for the range of a single chart; a page's range is a menu. No underlined tabs, no chips.
- **A switch** that is on is black (white in dark), so that green keeps its one meaning.

### Motion

Things move from where they come from, and leave the same way. Exits are faster than entrances.

| Name | Time | For |
|---|---|---|
| `press` | 160 ms | A press, a hover, a menu from its button |
| `surface` | 220 ms, out 140 | Dialogs, popovers, a tab's marker, a cross-fade |
| `panel` | 280 ms, out 200 | A deployment or a terminal over its page, the ground under a place |
| `travel` | 440 ms, back 320 | Coming closer: the card grows until it is the page, and shrinks back to its place |
| `settle` | 420 ms, a little past its end | One thing that is done: the check, the ring |

Everything uses one curve in (`.22, 1, .36, 1`) and one out (`.4, 0, 1, 1`). Reduced Motion makes
each an instant change; the words still change. The amber light of work moves only while there is
work.

**Waiting**: nothing for the first 200 ms. Then a page or the map shows the mark opening and
closing its road ([brand guide](../brand.md)); a list on the web and the iPhone shows the shapes of
its own rows, as many as last time. The Mac shows the mark everywhere. Bars, titles and tabs never
wait.

## Feedback

- **Buttons answer in place.** A save, test or backup button turns for about a second and a half
  into a drawn check and what happened ("Saved", "Backed Up"), then returns.
- **New rows mark their place** once (1.8 s); **removed rows leave in place** (160 ms) and the rest
  close up.
- **A double click is one press.** What opens, or slides into the place of what was pressed, does not
  take the second half.
- **Results stay on their object**: a channel's test shows on its row ("Delivered in 120 ms" or the
  error).
- **Toasts** are for what happens away from where you are, and for Put Back. What the open page shows by
  itself has none, and what has only begun ("Deploying api") has no check mark. What somebody else deleted
  is said on the list of projects and in the project it was in. Bottom right, on the
  phone at the bottom; red only for an error, which stays until it is read.
- On the iPhone what is done gives one light tap, what failed one heavier.

## Accessibility

Every state has a word, not only a colour: what is well and shows only its dot says it on hover and
to a screen reader, and trouble always comes with its word. Every control has a label. Focus is
always visible (a ring in the accent colour). Contrast meets WCAG AA in both modes. Everything works
from the keyboard: ⌘K to search, ? for shortcuts, Esc to step back, 1 to 9 for the places of what is
open. Text can be enlarged without anything being cut off.

## How a change is checked

Looked at in the running product, not only in code: light and dark; a phone, a tablet, a laptop and
a wide screen; empty, one, many, forty; loading, failed, offline; long names; keyboard only; Reduced
Motion. Moving things are recorded and looked at frame by frame. The same screen of all three apps
is laid side by side.
