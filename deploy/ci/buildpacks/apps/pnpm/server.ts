declare const process: any, require: any

const express = require("express")

// package.json allows newer versions of ms, but the lockfile holds this one.
const locked: string = require("ms/package.json").version
if (locked !== "2.0.0") throw new Error(`the lockfile was ignored: ms is ${locked}`)

// The same goes for the Node version package.json asks for.
if (!process.version.startsWith("v24.")) throw new Error(`engines.node was ignored: this is ${process.version}`)

// Only the build script needs esbuild, so it must not be in the image.
let left = true
try {
  require.resolve("esbuild")
} catch {
  left = false
}
if (left) throw new Error("a development package is in the image")

const app = express()
app.get("/", (_: unknown, res: { send(body: string): void }) => res.send("hello from pnpm\n"))
app.listen(process.env.PORT)
