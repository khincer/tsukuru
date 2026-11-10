import { Pressable, StyleSheet, Text, View } from "react-native";

import { useSession } from "../../session/SessionProvider";

// Last in the navigation, but signing out and revoking this device never needs a desktop (design.md §8).
export default function Settings() {
  const { signOut } = useSession();
  return (
    <View style={styles.pad}>
      <Pressable accessibilityRole="button" onPress={() => void signOut()}>
        <Text>Sign out</Text>
      </Pressable>
    </View>
  );
}

const styles = StyleSheet.create({ pad: { padding: 16, gap: 16 } });
