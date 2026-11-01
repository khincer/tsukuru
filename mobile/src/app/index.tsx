import { Link } from "expo-router";
import { Pressable, Text, View } from "react-native";

import { useSession } from "../session/SessionProvider";

export default function Home() {
  const { signOut } = useSession();
  return (
    <View style={{ flex: 1, alignItems: "center", justifyContent: "center", gap: 16 }}>
      <Text>Tsukuru</Text>
      <Link href="/sessions">
        <Text>Sessions</Text>
      </Link>
      <Link href="/approvals">
        <Text>Approvals</Text>
      </Link>
      <Pressable accessibilityRole="button" onPress={() => void signOut()}>
        <Text>Sign out</Text>
      </Pressable>
    </View>
  );
}
