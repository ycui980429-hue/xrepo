import { create } from "zustand";
import { api } from "@/lib/api";

/** 会话用户（服务端 /auth/profile 的返回）。 */
export interface User {
  username: string;
  displayName?: string;
  role?: string;
}

interface AuthState {
  user: User | null;
  loaded: boolean;
  error: string | null;
  /** 本机免登录模式：直接取 /auth/profile 建立会话。 */
  ensureSession: () => Promise<void>;
}

export const useAuth = create<AuthState>((set) => ({
  user: null,
  loaded: false,
  error: null,
  ensureSession: async () => {
    try {
      const user = await api<User>("/auth/profile");
      set({ user, loaded: true, error: null });
    } catch (error) {
      set({
        loaded: true,
        error: error instanceof Error ? error.message : String(error),
      });
    }
  },
}));
