import "./setup.css";

// Reports a data-saving connection, so no page downloads in the background.
Object.defineProperty(navigator, "connection", { value: { saveData: true }, configurable: true });
