const express = require("express")

const app = express()
app.get("/", (_, res) => res.send("hello from node\n"))
app.listen(process.env.PORT)
