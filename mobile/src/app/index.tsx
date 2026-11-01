import { Pressable, Text, View } from "react-native";

import { useSession } from "../session/SessionProvider";

export default function Home() {
  const { signOut } = useSession();
  return (
    <View style={{ flex: 1, alignItems: "center", justifyContent: "center", gap: 16 }}>
      <Text>Tsukuru</Text>
      <Pressable accessibilityRole="button" onPress={() => void signOut()}>
        <Text>Sign out</Text>
      </Pressable>
    </View>
  );
}
