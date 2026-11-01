import { render, screen } from "@testing-library/react-native";
import Home from "../app/index";

it("renders the placeholder screen as Text", async () => {
  await render(<Home />);
  expect(screen.getByText("Tsukuru")).toBeTruthy();
});
