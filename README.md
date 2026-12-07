# Conduit Connector File

The File plugin is one of [Conduit](https://github.com/ConduitIO/conduit) builtin plugins.
It provides both source and destination File connectors, allowing for a file to be either
a source, or a destination in a Conduit pipeline.

<!-- readmegen:description -->
## How it works

The Source connector listens for changes appended to the source file and
sends records with the changes.
The Destination connector receives records and writes them to a file.

### Source

The Source connector only cares to have a valid path, even if the file
doesn't exist, it will still run and wait until a file with the configured
name is there, then it will start listening to changes and sending records.
The file is followed by the connector itself.
A line is read once its newline has been written; a record is never a piece
of a line. A last line without a newline is held until its newline is
written or the file is rotated or truncated. A graceful stop does not emit
it either: the position stays at the start of that line and the whole line
is read after the restart. For writers that never terminate their last line, set
`quietPeriod` (off by default) and the line is also read once the file has
not changed for that long.
A line longer than `maxLineSize` (default 16 MiB) stops the source with
FILE_LINE_TOO_LONG; lines are never truncated. A path that is not a regular
file (a FIFO, a device) is refused.
When the file is rotated (renamed, removed or replaced) the source reads the
old file until its size has been stable for `rotation.settle` (default 1s):
a writer that still holds the old file open keeps appending until it is told
to reopen. Then it reads the new file from its first byte. The old file is
kept open for a few minutes and read again if it grows once more. When the file
is truncated (copytruncate) it is read again from its start; lines that
were written but not yet read when it was truncated now exist only in the
copy: with `rotatedPattern` the source finds the copy by its first bytes and
reads them from there, without it the source stops with
FILE_ROTATION_TAIL_UNREADABLE.
The source never skips the unread data of a rotated file silently. If it
cannot account for it, it stops with error code FILE_ROTATION_TAIL_UNREADABLE
(naming the path and the fix). That happens when the file the saved position
belongs to cannot be found after a restart (deleted, compressed, moved
away, or truncated in place), when a file was written between the rotated
file and the current one that the source never saw at the path (two
rotations in a row), and when a file is truncated with unread data in it. Set
`rotatedPattern`, a glob such as `app.log.*`, and the source finds the
rotation chain itself, orders it by modification time and reads each file
in turn: the old file's tail, the files in between from their first byte,
then the current file. A compressed rotated file cannot be read and stops
the source too. Operators who prefer to continue can set
`rotation.acceptLoss: true`: the source then logs the same code as a
warning, with the size of what it skips, and carries on.
A position records the file's identity (device, inode, a hash of its first
4 KiB) and the byte offset. On restart the source resumes at the offset if
the file at the path is that file (same inode, size at least the offset and
same first bytes; the device number may differ, it changes across remounts); if it was rotated while the connector
was stopped it finishes the rotated-away file (found by inode next to the
path, or among the files `rotatedPattern` matches) and then reads the new
file from its start. Positions written by
v0.10.x (a bare offset) are accepted if the offset is within the file and
follows a newline, with a warning (code FILE_POSITION_UNVERIFIABLE) that
gives the offset, size, inode and modification time, because such a position
carries no file identity: if the file was rotated while upgrading, the first
offset bytes of the current file are skipped. Otherwise the source refuses to
start with error code FILE_POSITION_UNVERIFIABLE. Other codes: FILE_POSITION_INVALID,
FILE_IDENTITY_UNKNOWN. After the first record, positions are in the new
format, which v0.10.x cannot read.

### Destination

> **Breaking change: the destination no longer opens an existing output it
> cannot prove it wrote.** Up to v0.13.0, when `<path>.committed` was
> missing, `Open` cut an existing output back to its last newline: a binary
> file, or a text file without a trailing newline, was shortened, possibly
> to 0 bytes. Now a non-empty output with no `<path>.committed` is refused
> with FILE_OUTPUT_UNCOMMITTED, and nothing is changed. A pipeline that
> points the destination at an output of v0.12.0 or earlier needs one action
> before it starts: if the file ends with a newline, create an empty
> `<path>.committed` next to it (`touch <path>.committed`, with the output's
> mode); if a crash may have left a partial last line, inspect the end of
> the file and remove the partial record, or set `allowTruncateUncommitted:
> true` for the first start to have `Open` cut the output back to its last
> newline (and unset it afterwards). An output the destination wrote itself
> (v0.13.0 or later) already has `<path>.committed` and is unaffected,
> except that a v0.13.0 marker followed by bytes is refused too (see
> Upgrading from v0.13.0 below), and the marker moves to a new format.

> **Output files created by earlier versions stay world-readable (0644).**
> This version creates them 0600, but it never changes the mode of an
> existing file: run `chmod 600` on the output files of existing pipelines.

The Destination connector will create the file if it doesn't exist, and
records with changes will be appended to the destination file when received.
A file created by the connector is readable and writable by its owner only
(mode 0600, further restricted by the process umask). The mode of an
existing file is never changed: **output files created by earlier versions
are world-readable (0644); run `chmod 600` on them after upgrading.**

#### Delivery semantics

Each record is one line: its bytes in the configured record format and a
newline. A batch is acknowledged only after it is on disk: the destination
writes the batch, fsyncs the output, records the new length of the output
in `<path>.committed` (next to the output) and fsyncs that file, and only
then returns. On `Open` it also fsyncs the output's directory, so a newly
created output survives a crash. A kill of the process, an operating-system
crash or a power loss therefore never loses an acknowledged record, provided
the storage honors fsync (a disk write cache without power-loss protection,
or a filesystem mounted without write barriers, can still lose data the
operating system reported as synced). Delivery is at-least-once: after a
crash the batch that was being written, and not yet acknowledged, is
delivered again, so the output can hold a record twice. After a failed
write (an I/O error, a full disk, a failed fsync) the destination refuses
further writes until it is opened again, so the next batch never lands
after part of the failed one.

Some filesystems (some network and FUSE filesystems) reject an fsync of a
directory as unsupported (EINVAL, ENOTSUP, EOPNOTSUPP). There `Open` fails
with FILE_DIR_SYNC_UNSUPPORTED, naming the directory and the error: without
that fsync a newly created output file may not survive an operating-system
crash or a power loss, and every record acknowledged into it would be lost
with it. To run on such a filesystem anyway, first create the output file
and `<path>.committed` and make their directory entries durable by other
means, for example `(umask 077 && touch <path> <path>.committed) && sync` (or, on Linux,
`sync -f <dir>` after creating them), then set
`dirSync.acceptUnsupported: true` on the destination. `Open` then logs the
same code as a warning and continues. Once both entries are durable the
missing fsync puts nothing at risk: the destination does not create, rename
or remove either file while it exists (a clean stop empties
`<path>.committed`, it does not remove it). If either file is deleted later,
`Open` creates it again, and the new file is exposed as below. With the
option set, what an operating-system crash or a power loss can do depends
on which entries were made durable first:

- If the output file's was not, the crash can lose the whole output, with
  every record acknowledged into it.
- If the output file's was but `<path>.committed`'s was not, the crash can
  lose `<path>.committed`. The next `Open` then finds a non-empty output
  with no committed-length file and fails with FILE_OUTPUT_UNCOMMITTED,
  without changing the output: it cannot tell this output from a file it
  never wrote. Inspect the end of the output. If it ends with a newline,
  create an empty `<path>.committed` and restart. If it ends in a partial
  record of the batch that was being written, remove that partial record,
  or set `allowTruncateUncommitted: true` for one start: with a `*/json`
  record format `Open` then removes what follows the last newline; its
  complete records stay and are delivered again, so they appear twice.

Any other error syncing the directory (EIO, ENOSPC, EROFS, and so on)
always fails `Open`.

Every Write ends with the two fsyncs, whatever its size. A larger batch
takes longer to write and sync than a smaller one, but it shares the fixed
cost of the fsyncs among all its records, so the cost per record falls by
orders of magnitude from batches of one record to batches of a thousand
(`BenchmarkDestinationWrite1` to `BenchmarkDestinationWrite1000` in
`destination_bench_test.go` measure it). So the destination batches by
default: `sdk.batch.size` defaults to 1000 and `sdk.batch.delay` to
`100ms`. The SDK collects the records the engine passes until at least
1000 are pending, or until 100ms after the first of them, and then hands
all pending records to one Write. It does not split what the engine
passes in one call, so a Write gets fewer than 1000 records when the
delay ends a partial batch, and 1000 or more otherwise: more when one
call brings many records at once (a 3000-record batch from the engine is
one Write of 3000). The delay bounds the latency batching adds. For one
Write per batch the engine passes, as before these defaults, set both
`sdk.batch.size` and `sdk.batch.delay` to 0 on the destination. Set both:
with only `sdk.batch.delay` at 0 a partial batch waits until it is full,
with no deadline, and with only `sdk.batch.size` at 0 the delay still
batches (the engine or the SDK then picks the batch size).

A process that is killed while writing (SIGKILL, the OOM killer) can leave
the file ending in part of a line: Linux stops a write at a page boundary
when the process is killed. On `Open` the destination cuts the file back
to the length L recorded in `<path>.committed`, and logs a warning with the
path, the old and new size and the number of bytes removed. Those bytes are
the start of a batch that was never acknowledged and is delivered again, so
the next record never lands on a partial line. After an operating-system
crash the recorded length can be behind the output by at most that one
batch (the output was synced, the length was not yet), and the cut removes
only that unacknowledged batch.

The cut happens only when `Open` can prove those bytes are that batch.
Before it writes a batch, the destination records in `<path>.committed`
where the batch ends (E) and fsyncs it; it then writes the batch, fsyncs the
output, and records the new length. The marker also holds the inode of the
output (on Windows the file index), and the device number for diagnostics.
`Open` cuts only when the inode is the same and L <= size <= E. The device
number is not compared, so a remount (overlay, NFS, a moved volume) after a
crash does not refuse the output.
Anything else fails with FILE_COMMITTED_LENGTH_MISMATCH and changes
nothing: a different file at the same path (replaced, copied or restored
from a backup), or bytes past E, which the batch in flight did not write
(for example records an older version appended after a downgrade, which may
be acknowledged data). This costs one more small write and fsync per batch
than v0.13.0 (three fsyncs instead of two).

`<path>.committed` is part of the output: keep it with the file (it has
the output file's mode), back it up and restore it together with the file,
and do not edit it. It holds 40 bytes (format v2: the magic `FILECMT2`, L, E,
device and inode) while the destination runs and is emptied when the
destination stops cleanly. v0.13.0 wrote 8 bytes (L alone), with no identity
and no E; see Upgrading below.

The destination never shortens a file it did not write, or whose committed
length it cannot prove. Without a recorded length `Open` therefore does the
following, and changes nothing unless it says so:

- The output is empty, or does not exist: it is created or used, and a
  length is recorded.
- The output is not empty and `<path>.committed` does not exist (a binary
  file, another program's file, an output of v0.12.0 or earlier, or one
  whose `<path>.committed` was deleted): `Open` fails with
  FILE_OUTPUT_UNCOMMITTED, naming the path, and leaves no
  `<path>.committed` behind. Point `path` at a new file, or, for an output
  of this connector that ends with a newline, create an empty
  `<path>.committed` and restart.
- `<path>.committed` exists but is empty (the destination stopped cleanly,
  or you created it) and the output ends with a newline: nothing is cut.
- `<path>.committed` is empty and the output does not end with a newline
  (a crash of v0.12.0 or earlier, or another program's file): `Open` fails
  with FILE_OUTPUT_TAIL_UNTERMINATED instead of guessing where the last
  complete record ends. Inspect the end of the file and remove the partial
  record, or truncate the file, then restart.

`allowTruncateUncommitted: true` is the explicit, loud opt-in for the last
two cases: `Open` then adopts the output, and cuts it back to its last
newline, **deleting everything after it, all of the file if it has no
newline**, and logs a warning with the path, the old and new size and the
bytes removed. It only cuts when a record cannot contain a newline. That is
decided by the record format's name: every format whose name ends in
`/json` (the default `opencdc/json`, and `debezium/json`) is encoded by the
SDK's JSON encoder, which escapes newlines inside strings and emits no
whitespace. With any other record format (for example `template`) a record
can contain a newline, so `Open` fails with FILE_OUTPUT_TAIL_UNTERMINATED
even with the setting. Use it for one start, on an output of v0.12.0 or
earlier that a crash may have torn, or on an output whose v0.13.0 marker is
followed by bytes (see Upgrading), and unset it afterwards. With a valid v2
`<path>.committed`, cutting back to L is crash recovery, always done when
the proof above holds, and needs no setting.

When the output is empty but `<path>.committed` holds a length (the output
was deleted or emptied), the destination starts again from empty with a
warning. When the output is shorter than the recorded length, or the
recorded length does not end a line, or the output is another file than the
one recorded, or longer than the end E of the batch in flight, `Open` fails
with FILE_COMMITTED_LENGTH_MISMATCH without changing anything. Neither a kill
nor an operating-system crash can cause this: the output was truncated,
replaced, appended to or restored from a backup without its
`<path>.committed`, or the storage lost writes it had reported as synced. Check the file. If it holds
what you expect and ends with a newline, replace `<path>.committed` with an
empty file and restart; the rules above for an empty length then apply.
Otherwise restore the output and `<path>.committed` together from the same
backup. A `<path>.committed` that is not 0, 8 or 40 bytes long, does not start with the v2 magic, is a symlink or
is not a regular file fails with FILE_COMMITTED_LENGTH_INVALID. A path that
is not a regular file (a device such as `/dev/stdout`, a FIFO) is written
as before, without `<path>.committed` and without fsync.

**The output file must be owned by this destination.** Do not point two
destinations, or any other writer, at the same path, and do not let a
source's `rotatedPattern` match `<path>.committed`. While it is open, the
destination holds an exclusive advisory lock on the output (`flock` on
unix; on Windows `LockFileEx` on one byte past the end of any real file, so
reads and writes are unaffected). A second destination, in the same process
or another, fails `Open` with FILE_OUTPUT_LOCKED and changes nothing. The
lock is advisory: a writer that does not take it (an editor, `echo >>`,
v0.12.0 or earlier) is not excluded, and is unsupported. That the output
has no other writer is a precondition of the committed-length marker: bytes
such a writer appends while a batch is in flight cannot be told from the
batch's own bytes, and a crash recovery then removes them.

Upgrading from v0.13.0: its `<path>.committed` holds only L (8 bytes), with no
identity and no E, so after a crash `Open` cannot tell whether the bytes past
L are a batch that was never acknowledged or records written since. If the
output is exactly L bytes long (a clean stop or a crash between batches), it
is kept and the marker is rewritten as v2 on this first `Open`. If it is
longer, `Open` fails with FILE_COMMITTED_LENGTH_MISMATCH and changes nothing:
inspect the end of the file. If the extra bytes are a torn batch, set
`allowTruncateUncommitted: true` for that one start and `Open` cuts back to
L; if they are records you want to keep, replace `<path>.committed` with an
empty file (the output must end with a newline). Once a v2 marker is written
this version can be stopped and started freely.

Downgrading. v0.13.0 does not know the v2 marker: while `<path>.committed`
holds 40 bytes it refuses to open the output with
FILE_COMMITTED_LENGTH_INVALID (it accepts only 0 or 8 bytes). The way back is
to **replace `<path>.committed` with an EMPTY file** (`: > <path>.committed`,
keeping its mode), after a clean stop, or after a crash once you have
checked that the output ends with a newline. **Do not delete it**: an older
version that finds no `<path>.committed` next to a non-empty output cuts it
back to its last newline, which is the data loss this section exists to
prevent (v0.13.0 does so, and v0.12.0 and earlier append without any
marker). v0.12.0 and earlier ignore `<path>.committed` altogether and append
to the output without updating it. After a clean stop the marker is empty
and nothing is lost when you upgrade again. After a crash it still holds a
marker, and if an older version then appends acknowledged records, the next
`Open` of this version finds the output longer than E and fails with
FILE_COMMITTED_LENGTH_MISMATCH without removing anything. Replace
`<path>.committed` with an empty file if the output ends with a newline
(see FILE_OUTPUT_TAIL_UNTERMINATED above if the older version was stopped
mid-write), then start this version again.

Windows: the destination is compile-checked on Windows but not tested
there. The output and `<path>.committed` are flushed with FlushFileBuffers;
the directory is not flushed (NTFS journals file creation).
`<path>.committed` is opened without following a reparse point (a
symlink, a junction), and one is refused by the opened handle's
attributes; for that it is opened directly, not through `file.WithOpener`.
On platforms that are neither unix nor Windows, a destination writing a
regular file fails to open: the connector cannot open `<path>.committed`
there without following a symlink.

An embedding engine can supply the open function through `file.WithOpener`
(both the source and the destination use it, the destination also for
`<path>.committed`, except on Windows) and a check for the directories
the source lists to find rotated files through `file.WithDirChecker`.<!-- /readmegen:description -->

## Source Configuration Parameters

<!-- readmegen:source.parameters.yaml -->
```yaml
version: 2.2
pipelines:
  - id: example
    status: running
    connectors:
      - id: example
        plugin: "file"
        type: source
        settings:
          # Path is the file path used by the connector to read/write records.
          # Type: string
          # Required: yes
          path: ""
          # MaxLineSize is the longest line, in bytes, that is read. A longer
          # line stops the source with the error FILE_LINE_TOO_LONG; a line is
          # never truncated.
          # Type: int
          # Required: no
          maxLineSize: "16777216"
          # QuietPeriod is opt-in and off (0) by default. By default the last
          # line of the file, when it has no trailing newline yet, is held until
          # its newline is written, the file is rotated or truncated, or the
          # connector is stopped gracefully, so a record is never a piece of a
          # line. Set a duration to also read such a line once the file has not
          # changed for that long, for writers that never terminate their last
          # line.
          # Type: duration
          # Required: no
          quietPeriod: "0"
          # RotatedPattern is a glob that matches the rotated files of the path,
          # for example "app.log.*" (relative to the directory of path unless it
          # is absolute). Wildcards are only allowed in the last component, so
          # the directory is literal; an embedding engine may refuse it
          # (file.WithDirChecker). With it the source finds the rotation chain
          # itself, orders it by modification time and reads every file in turn:
          # the tail of the file it was reading, the files rotated in between
          # from their first byte, then the current file. Without it the source
          # stops with the error FILE_ROTATION_TAIL_UNREADABLE when it cannot
          # account for a rotated file's unread tail. Compressed files are not
          # read.
          # Type: string
          # Required: no
          rotatedPattern: ""
          # RotationAcceptLoss makes the source continue, with a warning that
          # names the code and the size of what is skipped, when the unread tail
          # of a rotated file cannot be read, instead of stopping.
          # Type: bool
          # Required: no
          rotation.acceptLoss: "false"
          # RotationSettle is how long a rotated file's size must stay unchanged
          # before the source leaves it for the next file. A writer that still
          # holds the old file open (logrotate renames, then signals the program
          # later) keeps appending to it, and those lines are read first. A file
          # that grows again after the source left it is read again for a while.
          # 0 switches at once.
          # Type: duration
          # Required: no
          rotation.settle: "1s"
          # Maximum delay before an incomplete batch is read from the source. 0
          # returns what is already queued without waiting.
          # Type: duration
          # Required: no
          sdk.batch.delay: "0"
          # Maximum size of batch before it gets read from the source.
          # Type: int
          # Required: no
          sdk.batch.size: "100"
          # Specifies whether to use a schema context name. If set to false, no
          # schema context name will be used, and schemas will be saved with the
          # subject name specified in the connector (not safe because of name
          # conflicts).
          # Type: bool
          # Required: no
          sdk.schema.context.enabled: "true"
          # Schema context name to be used. Used as a prefix for all schema
          # subject names. If empty, defaults to the connector ID.
          # Type: string
          # Required: no
          sdk.schema.context.name: ""
          # Whether to extract and encode the record key with a schema.
          # Type: bool
          # Required: no
          sdk.schema.extract.key.enabled: "false"
          # The subject of the key schema. If the record metadata contains the
          # field "opencdc.collection" it is prepended to the subject name and
          # separated with a dot.
          # Type: string
          # Required: no
          sdk.schema.extract.key.subject: "key"
          # Whether to extract and encode the record payload with a schema.
          # Type: bool
          # Required: no
          sdk.schema.extract.payload.enabled: "false"
          # The subject of the payload schema. If the record metadata contains
          # the field "opencdc.collection" it is prepended to the subject name
          # and separated with a dot.
          # Type: string
          # Required: no
          sdk.schema.extract.payload.subject: "payload"
          # The type of the payload schema.
          # Type: string
          # Required: no
          sdk.schema.extract.type: "avro"
```
<!-- /readmegen:source.parameters.yaml -->

## Destination Configuration Parameters

<!-- readmegen:destination.parameters.yaml -->
```yaml
version: 2.2
pipelines:
  - id: example
    status: running
    connectors:
      - id: example
        plugin: "file"
        type: destination
        settings:
          # Path is the file path used by the connector to read/write records.
          # Type: string
          # Required: yes
          path: ""
          # AllowTruncateUncommitted lets Open work with an output it cannot
          # prove it wrote: a non-empty file with no <path>.committed file, or
          # an output that does not end with a newline and has no recorded
          # committed length. By default Open refuses both
          # (FILE_OUTPUT_UNCOMMITTED, FILE_OUTPUT_TAIL_UNTERMINATED) and never
          # shortens the file. When set, Open appends to such a file and, with a
          # */json record format, first cuts off everything after its last
          # newline: DATA THAT IS NOT A WHOLE LINE IS DELETED, up to the whole
          # file when it has no newline (a binary file). Set it only for an
          # output of v0.12.0 or earlier that a crash may have left with a
          # partial last line, and unset it again after the first start.
          # Type: bool
          # Required: no
          allowTruncateUncommitted: "false"
          # DirSyncAcceptUnsupported makes Open continue, with a warning, when
          # the filesystem rejects an fsync of the output's directory as
          # unsupported (EINVAL, ENOTSUP or EOPNOTSUPP; some network and FUSE
          # filesystems do). By default Open then fails with
          # FILE_DIR_SYNC_UNSUPPORTED. Without that fsync a newly created output
          # file may not survive an operating-system crash or a power loss, and
          # the records acknowledged into it are lost with it. Set it only after
          # creating the output file and <path>.committed and making their
          # directory entries durable by other means (see the connector's
          # description).
          # Type: bool
          # Required: no
          dirSync.acceptUnsupported: "false"
          # Maximum delay before an incomplete batch is written to the
          # destination.
          # Type: duration
          # Required: no
          sdk.batch.delay: "100ms"
          # Maximum size of batch before it gets written to the destination.
          # Type: int
          # Required: no
          sdk.batch.size: "1000"
          # Allow bursts of at most X records (0 or less means that bursts are
          # not limited). Only takes effect if a rate limit per second is set.
          # Note that if `sdk.batch.size` is bigger than `sdk.rate.burst`, the
          # effective batch size will be equal to `sdk.rate.burst`.
          # Type: int
          # Required: no
          sdk.rate.burst: "0"
          # Maximum number of records written per second (0 means no rate
          # limit).
          # Type: float
          # Required: no
          sdk.rate.perSecond: "0"
          # The format of the output record. See the Conduit documentation for a
          # full list of supported formats
          # (https://conduitdata.io/docs/using/connectors/configuration-parameters/output-format).
          # Type: string
          # Required: no
          sdk.record.format: "opencdc/json"
          # Options to configure the chosen output record format. Options are
          # normally key=value pairs separated with comma (e.g.
          # opt1=val2,opt2=val2), except for the `template` record format, where
          # options are a Go template.
          # Type: string
          # Required: no
          sdk.record.format.options: ""
          # Whether to extract and decode the record key with a schema.
          # Type: bool
          # Required: no
          sdk.schema.extract.key.enabled: "true"
          # Whether to extract and decode the record payload with a schema.
          # Type: bool
          # Required: no
          sdk.schema.extract.payload.enabled: "true"
```
<!-- /readmegen:destination.parameters.yaml -->

## How to build it

Run `make`.

## Testing

Run `make test` to run all the tests.

## Upgrading to v0.11.0

> **Output files created by earlier versions stay world-readable (0644).** This
> version creates new ones 0600 but never changes an existing file's mode. Run
> `chmod 600` on the output files of existing pipelines.

Behavior changes of the source:

* **Complete lines only.** A line is read once its newline is written. Before,
  a half-written last line was read at once and the rest of it later became a
  second record. A last line without a newline is now held until its newline
  is written or the file is rotated or truncated. A graceful stop does not
  emit it; the whole line is read after the restart.
  `quietPeriod` (off by default) opts back in to reading such a line after it
  has stayed unchanged for that long.
* **Rotation is followed, and never skipped silently.** Before, rotating the
  file ended the follow silently (empty records were emitted). Now the old file
  is finished and the new one is read from its first byte. When data of a
  rotated file cannot be accounted for the source stops with
  `FILE_ROTATION_TAIL_UNREADABLE`; the new optional `rotatedPattern` (for
  example `app.log.*`) lets it find and read the whole chain, and
  `rotation.acceptLoss: true` makes it continue with a warning instead. A
  copytruncate that leaves unread data behind stops the source too (with
  `rotatedPattern` the data is read from the copy).
* **New position format.** The first record after upgrading carries a position
  that includes the file's identity. v0.10.x cannot read it, so a downgrade
  needs the pipeline's position reset. Offset-only positions from v0.10.x are
  accepted when they are within the file and follow a newline, otherwise the
  source refuses to start (`FILE_POSITION_UNVERIFIABLE`) instead of guessing.
* **Lines have a size limit.** `maxLineSize` (default 16 MiB): a longer line
  stops the source with `FILE_LINE_TOO_LONG`; it is never truncated.
* **Destination files are 0600 only when created by this version.** Output
  files that earlier versions created are mode 0644 and keep it. **Run
  `chmod 600` on them.**
* **Reads go through the engine's opener** (`file.WithOpener`) on every open
  and re-open of the path; a path that is not a regular file is refused.

## Limitations

* The  Source connector only detects appended changes to the file, so it
  doesn't detect deletes or edits.
* `rotatedPattern` may only use wildcards in its last component (the directory
  is literal) and is checked against the embedding engine's directory policy
  (`file.WithDirChecker`) at configuration, at open and before every listing;
  a directory the policy does not allow is refused with
  `FILE_ROTATED_PATTERN_DENIED`, a wildcard directory with
  `FILE_ROTATED_PATTERN_INVALID`.
* Without `rotatedPattern` a rotated file is only found if it is still in the
  same directory under any name (renamed, found by inode) and the source never
  skips one silently: a deleted, compressed or moved rotated file, or a file
  written between the rotated one and the current one that the source never
  saw at the path, stops it with `FILE_ROTATION_TAIL_UNREADABLE`. Unrelated
  files are not mistaken for rotated ones: only names that start with the
  path's name followed by something other than a letter count. Reading
  compressed files (`.gz`) is not supported.
* `rotatedPattern` orders the chain by modification time: a file that was
  written to again after it was rotated (a writer that kept its old file
  open) can be ordered after the file it was rotated before, and a file
  rotated away and deleted before the source saw it cannot be known.
  Files with equal timestamps are included and ordered by the numeric suffix of
  their name (a long suffix is a date and ascends, a short one is logrotate's
  index and descends), then by inode. A file with an older timestamp than the
  file before it is not found.
* A truncation (copytruncate) is detected by the file shrinking or its first
  bytes changing, checked each time the read buffer is refilled. If unread
  data was in the file at the previous check, it exists only in the copy: with
  `rotatedPattern` it is read from the copy (identified by its first bytes);
  without, the source stops with `FILE_ROTATION_TAIL_UNREADABLE`. The bytes
  written between the last check and the truncation cannot be known.
* A graceful stop never emits the unterminated last line: the position stays at
  the start of that line and the whole line is read after the restart (at-least-once).
* A rotated file is left only after its size was stable for `rotation.settle`;
  a writer that signals "reopen" later than that, and appends once more to the
  old file, is still read (the finished file is held open for 5 minutes, at most
  16 of them). A file that is never written again after the source left it, and
  was rotated away and deleted unread, cannot be known.
* The connectors can only access local files on the machine where Conduit
  is running. So, running Conduit on a server means it can't access a file
  on your local machine.
* Currently, only works reliably with text files (may work with non-text
  files, but not guaranteed)

![scarf pixel](https://static.scarf.sh/a.png?x-pxid=42ff59b7-f26d-468d-8c8d-eafc530290cc)
