// RepoPick is what the repo picker has chosen: the Git connection, and the repo as
// PROJECT/name (or, when it can't be listed, as typed). url is a clone URL for the repo,
// which templates keep since they aren't tied to a connection.
export type RepoPick = { connectionId: string; owner: string; repo: string; defaultBranch?: string; url?: string }

export const emptyRepoPick: RepoPick = { connectionId: "", owner: "", repo: "" }

// repoFromUrl reads the owner and repo from a clone or browser URL, the way the backend
// does: /scm/PROJECT/name.git or /projects/PROJECT/repos/name on Bitbucket, /owner/name
// on GitHub. host is as people know it, without GitHub's api. prefix.
export function repoFromUrl(raw: string): { host: string; owner: string; repo: string } | null {
  let host = "", path = ""
  const scp = /^git@([^:/]+):(.+)$/.exec(raw.trim())
  if (scp) {
    host = scp[1]
    path = scp[2]
  } else {
    try {
      const u = new URL(raw.trim())
      host = u.host
      path = u.pathname
    } catch {
      return null
    }
  }
  const parts = path.split("/").filter(Boolean)
  const trim = (s: string) => s.replace(/\.git$/, "")
  const scm = parts.indexOf("scm")
  const projects = parts.indexOf("projects")
  let owner = "", name = ""
  if (scm >= 0 && parts.length === scm + 3) [owner, name] = [parts[scm + 1], trim(parts[scm + 2])]
  else if (projects >= 0 && parts[projects + 2] === "repos") [owner, name] = [parts[projects + 1], parts[projects + 3] ?? ""]
  else if (parts.length >= 2) [owner, name] = [parts[parts.length - 2], trim(parts[parts.length - 1])]
  if (!owner || !name) return null
  return { host: host.replace(/^api\./, ""), owner, repo: `${owner}/${name}` }
}
