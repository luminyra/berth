magpie.ready.then(async () => {
  const r = await magpie.tools.call("greet", { name: "page" })
  document.getElementById("out").textContent = r.text
})
