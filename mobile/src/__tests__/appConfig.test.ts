import config from "../../app.config";

it("targets Android only", () => {
  expect(config.platforms).toEqual(["android"]);
  expect(config.ios).toBeUndefined();
});

it("the camera plugin keeps the microphone out on Android", () => {
  const camera = config.plugins?.find((p) => Array.isArray(p) && p[0] === "expo-camera");
  expect(camera).toEqual(["expo-camera", { recordAudioAndroid: false }]);
});
