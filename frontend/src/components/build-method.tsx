import { useId } from "react"

import { AdvancedBuildSettings, BuildArgRows, defaultBuildOptions, sameBuildOptions, type BuildOptions } from "@/components/build-options"
import { RadioCards } from "@/components/deploy-strategy-settings"
import { InfoTip } from "@/components/info-tip"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import type { RepoSource, StaticSite } from "@/lib/api"

// BuildSettings are everything about how a repo app builds. Both methods keep their own
// fields, so switching back and forth loses nothing.
export interface BuildSettings extends BuildOptions {
  builder: "dockerfile" | "buildpacks"
  dockerfile: string
  staticSite: StaticSite | null
}

export const defaultStaticSite: StaticSite = { script: "build", output: "dist" }
export const defaultBuildSettings: BuildSettings = { ...defaultBuildOptions, builder: "dockerfile", dockerfile: "Dockerfile", staticSite: null }

type SavedBuild = Partial<Pick<RepoSource, "builder" | "dockerfile" | "staticSite" | "context" | "target" | "buildArgs">>

export function buildSettingsOf(repo: SavedBuild): BuildSettings {
  return {
    builder: repo.builder === "buildpacks" ? "buildpacks" : "dockerfile", dockerfile: repo.dockerfile || "Dockerfile", staticSite: repo.staticSite ?? null,
    context: repo.context || ".", target: repo.target ?? "", buildArgs: repo.buildArgs ?? {},
  }
}

export function sameBuildSettings(a: BuildSettings, b: BuildSettings) {
  return a.builder === b.builder && a.dockerfile === b.dockerfile && sameBuildOptions(a, b)
    && a.staticSite?.script === b.staticSite?.script && a.staticSite?.output === b.staticSite?.output
}

// BuildMethodFields choose between a Dockerfile and buildpacks, with the settings of the
// one that's chosen.
export function BuildMethodFields({ value, onChange, disabled, onRowRemoved, note }: {
  value: BuildSettings
  onChange: (v: BuildSettings) => void
  disabled?: boolean
  onRowRemoved?: () => void // The removed row's button had focus, so no blur follows
  note?: string // Why a method is already chosen
}) {
  const id = useId()
  const site = value.staticSite
  return (
    <div className="grid gap-4">
      <div className="grid gap-2">
        <span className="text-sm font-medium">Build with</span>
        <RadioCards label="Build with" className="grid-cols-2 @lg:grid-cols-2" value={value.builder} onChange={(builder) => onChange({ ...value, builder })}
          options={[
            { value: "dockerfile", title: "Dockerfile", description: "Your repo says how to build the image.", disabled },
            { value: "buildpacks", title: "Buildpacks", description: "aduana detects the language and builds it.", disabled },
          ]} />
        {note && <p role="status" className="text-muted-foreground text-xs">{note}</p>}
      </div>
      {value.builder === "dockerfile" ? (
        <>
          <div className="grid gap-2">
            <div className="flex items-center gap-1.5">
              <Label htmlFor={`${id}-dockerfile`}>Dockerfile path</Label>
              <InfoTip>Relative to the repo root, such as docker/api.Dockerfile. The built image must run as a normal user, not root.</InfoTip>
            </div>
            <Input id={`${id}-dockerfile`} placeholder="Dockerfile" value={value.dockerfile} disabled={disabled} onChange={(e) => onChange({ ...value, dockerfile: e.target.value })} />
          </div>
          <AdvancedBuildSettings value={value} onChange={(o) => onChange({ ...value, ...o })} disabled={disabled} onRowRemoved={onRowRemoved} />
        </>
      ) : (
        <>
          <p className="text-muted-foreground text-xs leading-relaxed">
            Works for Go, Node, .NET, Python, Rust, Java, PHP and Ruby. Apps that use pnpm need a Dockerfile.
          </p>
          <div className="grid gap-2">
            <div className="flex items-center gap-1.5">
              <Label htmlFor={`${id}-source`}>Source folder</Label>
              <InfoTip>The app&apos;s folder, relative to the repo root, for a repo that holds several apps.</InfoTip>
            </div>
            <Input id={`${id}-source`} placeholder="." value={value.context} disabled={disabled} onChange={(e) => onChange({ ...value, context: e.target.value })} />
          </div>
          <div className="grid gap-3 rounded-md border p-3">
            <div className="flex items-center gap-3">
              <Switch id={`${id}-static`} checked={!!site} disabled={disabled} onCheckedChange={(on) => onChange({ ...value, staticSite: on ? defaultStaticSite : null })} />
              <div className="flex items-center gap-1.5">
                <Label htmlFor={`${id}-static`}>Static site</Label>
                <InfoTip>For a site that a script builds and the browser runs, such as a Vite app. A web server serves the files.</InfoTip>
              </div>
            </div>
            {site && (
              <div className="grid grid-cols-2 gap-3">
                <div className="grid gap-2">
                  <Label htmlFor={`${id}-script`}>Build script</Label>
                  <Input id={`${id}-script`} placeholder={defaultStaticSite.script} value={site.script} disabled={disabled} onChange={(e) => onChange({ ...value, staticSite: { ...site, script: e.target.value } })} />
                </div>
                <div className="grid gap-2">
                  <Label htmlFor={`${id}-output`}>Output folder</Label>
                  <Input id={`${id}-output`} placeholder={defaultStaticSite.output} value={site.output} disabled={disabled} onChange={(e) => onChange({ ...value, staticSite: { ...site, output: e.target.value } })} />
                </div>
              </div>
            )}
          </div>
          <BuildArgRows value={value.buildArgs} onChange={(buildArgs) => onChange({ ...value, buildArgs })} disabled={disabled} onRowRemoved={onRowRemoved}
            noun="variable" title="Build variables"
            tip="Available while the app builds, not when it runs. Don't put secrets here. The app's E_* variables are passed too, and every build gets:" />
        </>
      )}
    </div>
  )
}
