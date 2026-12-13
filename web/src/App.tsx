import { useEffect, useState } from "react";
import { api, errorMessage } from "./api/client";
import type { PublicConfig, User } from "./api/types";
import { AuthScreen } from "./components/AuthScreen";
import { Workspace } from "./components/Workspace";

export function App() {
  const [booting, setBooting] = useState(true);
  const [user, setUser] = useState<User | null>(null);
  const [config, setConfig] = useState<PublicConfig | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    Promise.allSettled([api.publicConfig(), api.me()]).then((results) => {
      if (cancelled) return;
      const [pub, me] = results;
      if (pub.status === "fulfilled") setConfig(pub.value);
      if (me.status === "fulfilled") setUser(me.value.user);
      if (pub.status === "rejected" && me.status === "rejected") {
        setError(errorMessage(me.reason));
      }
      setBooting(false);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  if (booting) {
    return (
      <div className="boot">
        <span>Zeno</span>
      </div>
    );
  }

  if (!user) {
    return (
      <>
        {error ? <div className="banner">{error}</div> : null}
        <AuthScreen config={config} onAuthed={setUser} />
      </>
    );
  }

  return <Workspace user={user} onLogout={() => setUser(null)} />;
}
