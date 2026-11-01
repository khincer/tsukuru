import NetInfo from "@react-native-community/netinfo";
import { AppState } from "react-native";

import type { Signals } from "./stream";

// Resume signals for the stream: the app returns to the foreground, or the network comes back
// (reachability goes from not-connected to connected). The first NetInfo report is a baseline, not a signal.
export function rnSignals(): Signals {
  return {
    subscribe(onResume) {
      const app = AppState.addEventListener("change", (s) => {
        if (s === "active") onResume();
      });
      let online: boolean | null = null;
      const net = NetInfo.addEventListener((state) => {
        const now = state.isConnected === true;
        if (online === false && now) onResume();
        online = now;
      });
      return () => {
        app.remove();
        net();
      };
    },
  };
}
