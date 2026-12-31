// Pages download in the background after the shell settles; tests report a data-saving connection so only the pages they open download.
Object.defineProperty(navigator, "connection", { value: { saveData: true }, configurable: true });
