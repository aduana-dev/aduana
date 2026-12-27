// Stands in for a malicious package: install scripts run during the build, so the registry
// login must not be readable from here.
const fs = require("fs")

const places = ["/docker/config.json", `${process.env.DOCKER_CONFIG}/config.json`, `${process.env.HOME}/.docker/config.json`]
const found = places.filter((file) => fs.existsSync(file))
if (process.env.CNB_REGISTRY_AUTH) found.push("CNB_REGISTRY_AUTH")
if (found.length > 0) {
  console.error(`An install script can reach the registry login: ${found.join(", ")}`)
  process.exit(1)
}
