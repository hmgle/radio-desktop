import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./overlay.css";
import { OverlayApp } from "./OverlayApp";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <OverlayApp />
  </StrictMode>,
);
