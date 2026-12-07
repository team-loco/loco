const http = require("node:http");

http
  .createServer((request, response) => {
    response.end(request.url === "/healthz" ? "ok\n" : "built by railpack\n");
  })
  .listen(8080);
