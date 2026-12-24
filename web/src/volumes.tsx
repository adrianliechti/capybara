// The volumes, which are the disks and images of guests.
import { useRef, useState, type ReactNode } from "react";
import { CopyPlus, Database, Download, HardDrive, Package, Plus, Trash2, Upload } from "lucide-react";
import { api, at, look, message, useVolumes } from "./api";
import { bytes, diskTitle, list, loss } from "./format";
import { guestLink } from "./guests";
import { download, upload } from "./transfers";
import type { Disk, Volume } from "./types";
import { Button, Empty, exact, Input, Lead, Loading, Meter, Notice, Page, Panel, Problem, Segmented, Select, useAsk, useTell } from "./ui";

const nameHint = "Up to 32 letters, digits, dots, dashes and underscores.";
const nameInput = { name: "name", required: true, maxLength: 37, pattern: "((usb|sata)[2-9]?:)?[A-Za-z0-9._\\-]+", ...exact };
const prefix = (volume: string) => (volume.includes(":") ? `${volume.split(":")[0]}:` : "");

/** Which disk a new volume goes to, if there is a choice. */
function Place({ disks }: { disks: Disk[] }) {
  const ready = disks.filter((d) => d.volumes_ready);
  const [disk, setDisk] = useState(ready[0]?.disk || "");
  return (
    <>
      <input type="hidden" name="disk" value={disk && `${disk}:`} />
      {ready.length > 1 && (
        <Select label="On" value={disk} onChange={setDisk} options={ready.map((d) => ({ value: d.disk, label: `${diskTitle(d.disk)}, ${bytes(d.free)} free` }))} />
      )}
    </>
  );
}

export function VolumesPage() {
  const { data: disks, error } = useVolumes(4000);
  const ask = useAsk();
  const create = () =>
    ask({
      title: "New volume",
      action: "Create",
      content: (
        <>
          <Input label="Name" hint={nameHint} autoFocus {...nameInput} />
          <Input label="Size in GiB" hint="It only takes the space that a guest fills." name="size" type="number" inputMode="numeric" min={1} max={512} defaultValue={8} required />
          <Place disks={disks!} />
        </>
      ),
      run: async (data) => {
        await api("POST", "/v1/volumes", { name: `${data.get("disk")}${data.get("name")}`, size_mib: Number(data.get("size")) * 1024, from: "" });
        await look();
      },
    });
  const send = () =>
    ask({
      title: "Upload",
      action: "Upload",
      content: <UploadFields disks={disks!} />,
      run: (data) => {
        const name = `${data.get("disk")}${data.get("name")}`;
        if (disks!.some((d) => d.volumes.some((v) => v.name === name))) throw new Error(`There already is a volume ${name}. Choose another name.`);
        upload(data.get("file") as File, name, data.get("kind") === "image");
      },
    });
  return (
    <Page
      title="Volumes"
      description="Disks for your guests, and the images they start from."
      aside={
        <>
          <Button icon={Upload} disabled={!disks?.length} onClick={send}>
            Upload
          </Button>
          <Button icon={Plus} kind="primary" disabled={!disks?.length} onClick={create}>
            New volume
          </Button>
        </>
      }
    >
      <Problem error={error} />
      {!disks ? (
        !error && <Loading />
      ) : !disks.length ? (
        <Panel flush>
          <Empty icon={HardDrive} title="No disk">
            The machine has no disk that Capybara OS could use.
          </Empty>
        </Panel>
      ) : (
        disks.map((d) => <DiskPanel key={d.disk} disk={d} />)
      )}
    </Page>
  );
}

function UploadFields({ disks }: { disks: Disk[] }) {
  const name = useRef<HTMLInputElement>(null);
  const [kind, setKind] = useState("disk");
  const chosen = async (file?: File) => {
    if (!file) return;
    if (!name.current!.value) {
      name.current!.value = file.name.replace(/(\.(raw|img|elf|gz))+$/i, "").replace(/[^A-Za-z0-9._-]/g, "-").slice(0, 32);
    }
    const start = new Uint8Array(await file.slice(0, 4).arrayBuffer());
    setKind(String(start) === "127,69,76,70" ? "image" : "disk"); // ELF
  };
  return (
    <>
      <Input
        label="File"
        hint="A raw image of a disk, one that you downloaded here (.raw.gz), or a program that starts guests, such as debian.elf."
        name="file"
        type="file"
        required
        onChange={(e) => chosen(e.target.files?.[0])}
      />
      <input type="hidden" name="kind" value={kind} />
      <Segmented
        label="It is"
        value={kind}
        onChange={setKind}
        options={[
          { value: "disk", label: "The disk of a guest" },
          { value: "image", label: "An image that starts guests" },
        ]}
      />
      <Input label="Name of the new volume" hint={nameHint} ref={name} {...nameInput} />
      <Place disks={disks} />
    </>
  );
}

function DiskPanel({ disk: d }: { disk: Disk }) {
  const title = diskTitle(d.disk);
  return (
    <Panel
      flush
      title={title}
      aside={
        d.volumes_ready && (
          <span className="muted">
            {bytes(d.free)} free of {bytes(d.total)}
          </span>
        )
      }
    >
      {d.volumes_ready && (
        <div className="space">
          <Meter value={d.total - d.free} max={d.total} label={`Space in use on ${title}`} />
          {d.files > 0 && <small>{bytes(d.files)} of it are files of the shell.</small>}
        </div>
      )}
      {d.read_only && (
        <div className="space">
          <Notice tone="danger">This disk is read-only.{d.damaged && " Files are missing because the disk is damaged."}</Notice>
        </div>
      )}
      {!d.volumes_ready ? (
        <Empty icon={HardDrive} title="No place for volumes">
          <code>volume format</code> in the shell of Capybara OS makes one, if the disk is large enough.
        </Empty>
      ) : !d.volumes.length ? (
        <Empty icon={Database} title="No volumes yet">
          A volume is the disk of a guest, or an image that starts one.
        </Empty>
      ) : (
        <table className="data-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>For</th>
              <th className="number">Size</th>
              <th className="number">Used</th>
              <th className="number">Shared</th>
              <th>
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {d.volumes.map((v) => (
              <Row key={v.name} volume={v} />
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}

function purpose(v: Volume): ReactNode {
  if (v.image) return "Image that starts guests";
  if (v.copied) return "Being copied";
  const guest = (name: string) => (
    <a key={name} href={guestLink(name)}>
      {name}
    </a>
  );
  if (v.user) return <>Runs in {guest(v.user)}</>;
  if (v.needed_by.length) return <>Disk of {v.needed_by.map((name, i) => [i ? ", " : "", guest(name)])}</>;
  return <span className="muted">No guest</span>;
}

function Row({ volume: v }: { volume: Volume }) {
  const ask = useAsk();
  const tell = useTell();
  const sync = (
    <>
      Type <code>sync</code> in the guest first, for all that it has in memory.
    </>
  );

  const clone = () =>
    ask({
      title: `Clone ${v.name}`,
      action: "Clone",
      content: (
        <>
          <p>The clone has the same contents and takes no space until one of the two changes.</p>
          {v.user && (
            <p>
              {v.user} runs, so the clone is like its disk after a loss of power. {sync}
            </p>
          )}
          <Input label="Name of the clone" hint={nameHint} defaultValue={`${v.name.slice(0, 26)}-copy`} autoFocus {...nameInput} />
        </>
      ),
      run: async (data) => {
        const name = String(data.get("name"));
        await api("POST", "/v1/volumes", { name: name.includes(":") ? name : prefix(v.name) + name, size_mib: 0, from: v.name });
        await look();
      },
    });

  const fetchIt = () => {
    if (!v.user) return download(v.name).catch((e) => tell("That did not work", message(e)));
    ask({
      title: `Download ${v.name}`,
      action: "Download",
      content: (
        <p>
          {v.user} uses this volume, so you get a copy as of now, like its disk after a loss of power. {sync} The guest goes on meanwhile.
        </p>
      ),
      run: () => download(v.name),
    });
  };

  const remove = () => {
    if (v.copied) return tell(`${v.name} is in use`, "It is being copied. Wait until that is done.");
    if (v.user) return tell(`${v.name} is in use`, `Stop the guest ${v.user} first.`);
    ask({
      title: `Delete the volume ${v.name}?`,
      danger: true,
      action: "Delete",
      content: (
        <>
          <p>{v.image ? "The image is lost. Guests that run already go on, but cannot start again without it." : loss(v)}</p>
          {v.needed_by.length > 0 && (
            <p>
              <strong>
                {list(v.needed_by)} {v.needed_by.length > 1 ? "do" : "does"} not start without it.
              </strong>
            </p>
          )}
        </>
      ),
      run: async () => {
        await api("DELETE", at("volumes", v.name));
        await look();
      },
    });
  };

  return (
    <tr>
      <td>
        <Lead icon={v.image ? Package : Database}>
          <span className="name">{v.name}</span>
        </Lead>
      </td>
      <td className="wide">{purpose(v)}</td>
      <td className="number" data-label="Size">
        {bytes(v.size)}
      </td>
      <td className="number" data-label="Used">
        {bytes(v.used)}
      </td>
      <td className="number" data-label="Shared">
        {v.shared > 0 && bytes(v.shared)}
      </td>
      <td className="actions">
        <Button small kind="subtle" icon={CopyPlus} aria-label={`Clone ${v.name}`} onClick={clone}>
          Clone
        </Button>
        <Button small kind="subtle" icon={Download} aria-label={`Download ${v.name}`} onClick={fetchIt}>
          Download
        </Button>
        <Button small kind="subtle" className="ends" icon={Trash2} aria-label={`Delete ${v.name}`} onClick={remove}>
          Delete
        </Button>
      </td>
    </tr>
  );
}
